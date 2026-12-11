package btcfw

import (
	"context"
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

	require.NoError(t, node.Stop())
	require.NoError(t, node.Stop()) // idempotent
}
