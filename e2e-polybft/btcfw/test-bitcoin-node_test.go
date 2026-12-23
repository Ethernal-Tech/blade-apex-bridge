package btcfw

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Ethernal-Tech/bitcoin-infrastructure/common"
	"github.com/Ethernal-Tech/bitcoin-infrastructure/provider"
	"github.com/Ethernal-Tech/bitcoin-infrastructure/sendtx"
	"github.com/stretchr/testify/require"
)

func skipWithoutBitcoind(t *testing.T) {
	t.Helper()

	if err := CheckBitcoindBinary(); err != nil {
		t.Skip(err.Error())
	}
}

// TestNodeFundDepositMine runs a regtest node, funds a wallet, mines by hand, fills the mempool and
// confirms a SKY deposit signed by the framework's own wallet.
func TestNodeFundDepositMine(t *testing.T) {
	skipWithoutBitcoind(t)

	ctx := context.Background()

	node, err := StartNode(t, NodeConfig{})
	require.NoError(t, err)
	require.False(t, node.MinerRunning())

	height, err := node.BlockCount(ctx)
	require.NoError(t, err)
	require.EqualValues(t, CoinbaseMaturityBlocks, height)

	user, err := NewWallet(common.NetworkRegtest)
	require.NoError(t, err)

	_, err = node.Fund(ctx, user.Address(), 200_000)
	require.NoError(t, err)

	// a bridge address that is not ours; any valid address does
	bridge, err := NewWallet(common.NetworkRegtest)
	require.NoError(t, err)

	tx, err := sendtx.CreateBridgingTx(ctx, node.Provider(), sendtx.BridgingTxDto{
		Network:          common.NetworkRegtest,
		SenderAddr:       user.Address(),
		SenderTaprootKey: user.InternalKey(),
		BridgeAddr:       bridge.Address(),
		DstChainID:       3,
		Receiver:         sendtx.Receiver{Encoding: sendtx.EncodingEVM, Bytes: make([]byte, 20)},
		Amount:           50_000,
		BridgingFee:      1_000,
		FeeRate:          provider.FeeRate(2),
	})
	require.NoError(t, err)

	signed, err := user.SignPSBT(tx.Packet)
	require.NoError(t, err)

	txid, err := node.Provider().Broadcast(ctx, signed)
	require.NoError(t, err)
	require.NoError(t, node.ConfirmTx(ctx, txid.String()))

	dep, err := sendtx.ParseDeposit(signed, [][]byte{bridge.PkScript()}, user.PkScript())
	require.NoError(t, err)
	require.EqualValues(t, 51_000, dep.Value)

	// background miner
	before, err := node.BlockCount(ctx)
	require.NoError(t, err)

	node.StartMiner(200 * time.Millisecond)
	require.True(t, node.MinerRunning())
	require.Eventually(t, func() bool {
		h, err := node.BlockCount(ctx)

		return err == nil && h >= before+2
	}, 30*time.Second, 100*time.Millisecond)

	// the mempool filler stops the miner and holds transactions back
	txids, err := node.FillMempool(ctx, 2, 0)
	require.NoError(t, err)
	require.Len(t, txids, 2)
	require.False(t, node.MinerRunning())

	size, err := node.MempoolSize(ctx)
	require.NoError(t, err)
	require.GreaterOrEqual(t, size, 2)

	// MineOnly leaves out what it was not given
	mempool, err := node.Mempool(ctx)
	require.NoError(t, err)
	require.Subset(t, mempool, txids)

	left := mempool[len(mempool)-1] // the last one is nobody's parent

	_, err = node.MineOnly(ctx, mempool[:len(mempool)-1])
	require.NoError(t, err)

	mempool, err = node.Mempool(ctx)
	require.NoError(t, err)
	require.Equal(t, []string{left}, mempool)

	_, err = node.MineOnly(ctx, nil)
	require.NoError(t, err)

	mempool, err = node.Mempool(ctx)
	require.NoError(t, err)
	require.Equal(t, []string{left}, mempool)

	require.NoError(t, node.Stop())
	require.NoError(t, node.Stop()) // idempotent
}

func TestCheckBitcoindVersion(t *testing.T) {
	t.Parallel()

	require.NoError(t, checkBitcoindVersion(MinBitcoindVersion))
	require.NoError(t, checkBitcoindVersion(MinBitcoindVersion+10000))

	err := checkBitcoindVersion(MinBitcoindVersion - 1)
	require.Error(t, err)
	require.Contains(t, err.Error(), "too old")
	require.Contains(t, err.Error(), EnvBitcoindBinary)
}

// TestRunMinerStopWaitsForInFlightCall checks that when runMiner returns no mining call is in
// flight, and that a call that is running when the context is cancelled is not cancelled with it.
// The fake mining call blocks on a channel, so the test does not depend on timing.
func TestRunMinerStopWaitsForInFlightCall(t *testing.T) {
	t.Parallel()

	var (
		calls      atomic.Int64
		finished   atomic.Int64
		cancelSeen atomic.Bool
		started    = make(chan struct{}, 1)
		release    = make(chan struct{})
	)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})

	go func() {
		defer close(done)

		runMiner(ctx, time.Millisecond, func(callCtx context.Context) error {
			calls.Add(1)

			select {
			case started <- struct{}{}:
			default:
			}

			<-release // a slow generatetoaddress

			if callCtx.Err() != nil {
				cancelSeen.Store(true)
			}

			finished.Add(1)

			return nil
		})
	}()

	<-started
	cancel() // stop while the first call is in flight

	select {
	case <-done:
		t.Fatal("runMiner returned while a mining call was in flight")
	case <-time.After(20 * time.Millisecond):
	}

	close(release)
	<-done // when runMiner has returned, no call is in flight and none starts later

	require.False(t, cancelSeen.Load(), "the in-flight call must not see the cancellation")
	require.Equal(t, calls.Load(), finished.Load(), "no call is left in flight")
}

// TestStopMinerKeepsHeightStable stops the real miner and checks that the height stays the same
// over several intervals. It is a smoke test with a real node and real time; the deterministic
// check of the stop is TestRunMinerStopWaitsForInFlightCall.
func TestStopMinerKeepsHeightStable(t *testing.T) {
	skipWithoutBitcoind(t)

	const interval = 100 * time.Millisecond

	ctx := context.Background()

	node, err := StartNode(t, NodeConfig{MineInterval: interval})
	require.NoError(t, err)

	start, err := node.BlockCount(ctx)
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		h, err := node.BlockCount(ctx)

		return err == nil && h > start
	}, 30*time.Second, interval/2)

	node.StopMiner()
	require.False(t, node.MinerRunning())

	stopped, err := node.BlockCount(ctx)
	require.NoError(t, err)

	time.Sleep(6 * interval)

	after, err := node.BlockCount(ctx)
	require.NoError(t, err)
	require.Equal(t, stopped, after)
}
