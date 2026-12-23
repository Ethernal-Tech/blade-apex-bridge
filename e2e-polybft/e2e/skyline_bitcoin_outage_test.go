package e2e

import (
	"context"
	"fmt"
	"math/big"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/0xPolygon/polygon-edge/e2e-polybft/btcfw"
	"github.com/0xPolygon/polygon-edge/e2e-polybft/cardanofw"
	btcsendtx "github.com/Ethernal-Tech/bitcoin-infrastructure/sendtx"
	"github.com/stretchr/testify/require"
)

const (
	outageRetries  = 60
	outageWaitTime = 10 * time.Second
)

// bitcoinPayout is a request from Prime to a new Bitcoin address.
type bitcoinPayout struct {
	txHash   string // of the request on Prime
	receiver *cardanofw.TestApexUser
	sats     int64
}

// bridgeToPrime bridges sats of the user to Prime and waits until they are credited.
func bridgeToPrime(
	t *testing.T, ctx context.Context, apex *cardanofw.ApexSystem, user *cardanofw.TestApexUser, sats int64,
) {
	t.Helper()

	tokens, err := apex.GetBridgingTokensInfo(cardanofw.ChainIDBitcoin, cardanofw.ChainIDPrime, cardanofw.BTCTokenID)
	require.NoError(t, err)

	amount := cardanofw.SatToWei(big.NewInt(sats))

	_, err = apex.SubmitBridgingRequest(cardanofw.SubmitBridgingRequestData{
		Context: ctx, SourceChain: cardanofw.ChainIDBitcoin, DestinationChain: cardanofw.ChainIDPrime,
		Sender: user, WeiAmount: amount, SrcTokenID: cardanofw.BTCTokenID,
		Receivers: []*cardanofw.TestApexUser{user}, TokensInfo: tokens,
	})
	require.NoError(t, err)
	require.NoError(t, apex.WaitForExactAmount(
		ctx, user, cardanofw.ChainIDPrime, amount, outageRetries, outageWaitTime, tokens.DstTokenName))
}

// requestBitcoinPayout sends sats of wBTC from Prime to a new Bitcoin address and does not wait.
func requestBitcoinPayout(
	t *testing.T, ctx context.Context, apex *cardanofw.ApexSystem, btc *cardanofw.TestBitcoinChain,
	user *cardanofw.TestApexUser, sats int64,
) bitcoinPayout {
	t.Helper()

	addr, err := btcfw.NewReceiveAddress(btcfw.ScriptClassP2WPKH, btc.Config().Network)
	require.NoError(t, err)

	return requestBitcoinPayoutTo(t, ctx, apex, user, addr, sats)
}

// requestBitcoinPayoutTo is requestBitcoinPayout to the given address.
func requestBitcoinPayoutTo(
	t *testing.T, ctx context.Context, apex *cardanofw.ApexSystem, user *cardanofw.TestApexUser, addr string, sats int64,
) bitcoinPayout {
	t.Helper()

	tokens, err := apex.GetBridgingTokensInfo(cardanofw.ChainIDPrime, cardanofw.ChainIDBitcoin, cardanofw.WBTCTokenID)
	require.NoError(t, err)

	payout := bitcoinPayout{
		receiver: &cardanofw.TestApexUser{HasBitcoinWallet: true, BitcoinAddress: addr}, sats: sats,
	}

	payout.txHash, err = apex.SubmitBridgingRequest(cardanofw.SubmitBridgingRequestData{
		Context: ctx, SourceChain: cardanofw.ChainIDPrime, DestinationChain: cardanofw.ChainIDBitcoin,
		Sender: user, WeiAmount: cardanofw.SatToWei(big.NewInt(sats)), SrcTokenID: cardanofw.WBTCTokenID,
		Receivers: []*cardanofw.TestApexUser{payout.receiver}, TokensInfo: tokens,
	})
	require.NoError(t, err)

	return payout
}

// waitForStuckBatch mines empty blocks until the relayer has submitted a batch, and returns its txid.
// The batch stays in the mempool. The blocks are needed: the batchers build nothing while the height of
// the chain is near a multiple of their rounding threshold, so on a chain that stands still at such a
// height there would never be a batch. The background miner must be stopped.
func waitForStuckBatch(
	t *testing.T, ctx context.Context, btc *cardanofw.TestBitcoinChain, blockInterval time.Duration,
) string {
	t.Helper()

	node := btc.Node()

	for start := time.Now().UTC(); time.Since(start) < 15*time.Minute; {
		_, err := node.MineOnly(ctx, nil)
		require.NoError(t, err)

		for mined := time.Now().UTC(); time.Since(mined) < blockInterval; time.Sleep(500 * time.Millisecond) {
			mempool, err := node.Mempool(ctx)
			require.NoError(t, err)

			if len(mempool) > 0 {
				require.Len(t, mempool, 1, "only the batch may be in the mempool")

				return mempool[0]
			}
		}
	}

	require.FailNow(t, "the relayer has not submitted a batch")

	return ""
}

func waitForBitcoinPayout(t *testing.T, ctx context.Context, apex *cardanofw.ApexSystem, payout bitcoinPayout) {
	t.Helper()

	require.NoError(t, apex.WaitForExactAmount(ctx, payout.receiver, cardanofw.ChainIDBitcoin,
		cardanofw.SatToWei(big.NewInt(payout.sats)), outageRetries, outageWaitTime, cardanofw.BitcoinCurrencyChainSpecific))
}

// requireBitcoinPayouts checks that the bridge has paid exactly these payouts, each once, and has
// cancelled no batch.
func requireBitcoinPayouts(
	t *testing.T, ctx context.Context, btc *cardanofw.TestBitcoinChain, payouts ...bitcoinPayout,
) {
	t.Helper()

	spends, err := btc.BridgeSpends(ctx)
	require.NoError(t, err)

	requirePayouts(t, spends, payouts...)
}

// requirePayouts is requireBitcoinPayouts for the given transactions of the bridge.
func requirePayouts(t *testing.T, spends []cardanofw.BitcoinBridgeSpend, payouts ...bitcoinPayout) {
	t.Helper()

	var paid []int64

	for _, spend := range spends {
		require.Empty(t, spend.CancelTags, "%s cancels a batch", spend.TxID)

		paid = append(paid, spend.PayoutSats...)
	}

	expected := make([]int64, 0, len(payouts))
	for _, payout := range payouts {
		expected = append(expected, payout.sats)
	}

	require.ElementsMatch(t, expected, paid, "every request must be paid exactly once")
}

// Test_SkylineBitcoin_RelayerDown stops the relayer before a batch is confirmed on Blade. Nothing
// may reach Bitcoin until it runs again, and then the batch must be submitted. The relayer is
// restarted once more while the batch waits in the mempool: it must not submit a second one.
func Test_SkylineBitcoin_RelayerDown(t *testing.T) {
	if cardanofw.ShouldSkipE2RRedundantTests() {
		t.Skip()
	}

	ctx, cncl := context.WithCancel(context.Background())
	defer cncl()

	apex, btc := setupBitcoinSkyline(t, ctx, 2, 1)

	defer func() {
		require.True(t, apex.ApexBridgeProcessesRunning())
	}()

	user, node := apex.Users[0], btc.Node()

	bridgeToPrime(t, ctx, apex, user, 5_000_000)

	batchBefore, err := apex.GetLastConfirmedBatchID(cardanofw.ChainIDBitcoin)
	require.NoError(t, err)

	require.NoError(t, apex.StopRelayer())

	payout := requestBitcoinPayout(t, ctx, apex, btc, user, 1_000_000)

	require.Eventually(t, func() bool {
		id, err := apex.GetLastConfirmedBatchID(cardanofw.ChainIDBitcoin)

		return err == nil && id == batchBefore+1
	}, 10*time.Minute, 2*time.Second, "Blade has not confirmed the batch")

	fmt.Println("the batch is confirmed on Blade and the relayer is down")

	// many blocks go by, more than the relayer waits before it cancels a batch it has submitted
	time.Sleep(30 * time.Second)
	node.StopMiner()

	size, err := node.MempoolSize(ctx)
	require.NoError(t, err)
	require.Zero(t, size, "nothing may be submitted without the relayer")
	requireBitcoinPayouts(t, ctx, btc)

	// no block is mined, so the batch stays in the mempool
	require.NoError(t, apex.StartRelayer(ctx))
	require.Eventually(t, func() bool {
		size, err := node.MempoolSize(ctx)

		return err == nil && size > 0
	}, 3*time.Minute, time.Second, "the relayer has not submitted the batch after its restart")

	fmt.Println("the batch is submitted, restarting the relayer")

	require.NoError(t, apex.StopRelayer())
	require.NoError(t, apex.StartRelayer(ctx))
	time.Sleep(20 * time.Second)

	size, err = node.MempoolSize(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, size, "the batch must be in the mempool once")

	node.StartMiner(btcfw.DefaultMineInterval)
	waitForBitcoinPayout(t, ctx, apex, payout)

	// a second submission would only show later
	time.Sleep(30 * time.Second)
	requireBitcoinPayouts(t, ctx, btc, payout)

	batchAfter, err := apex.GetLastConfirmedBatchID(cardanofw.ChainIDBitcoin)
	require.NoError(t, err)
	require.Equal(t, batchBefore+1, batchAfter)
}

// Test_SkylineBitcoin_ValidatorDown stops the components of validators one by one. With 3 of 4 the
// bridge still pays out. With 2 of 4 there is no quorum: no request is confirmed and no batch is
// made. When a validator comes back, the waiting request is paid, once.
func Test_SkylineBitcoin_ValidatorDown(t *testing.T) {
	if cardanofw.ShouldSkipE2RRedundantTests() {
		t.Skip()
	}

	ctx, cncl := context.WithCancel(context.Background())
	defer cncl()

	apex, btc := setupBitcoinSkyline(t, ctx, 2, 1)

	defer func() {
		require.True(t, apex.ApexBridgeProcessesRunning())
	}()

	require.Equal(t, 4, apex.GetValidatorsCount())

	// the first validator has the API and the relayer, so the last two are stopped
	var (
		user          = apex.Users[0]
		third, fourth = apex.GetValidator(t, 2), apex.GetValidator(t, 3)
	)

	bridgeToPrime(t, ctx, apex, user, 5_000_000)

	require.NoError(t, fourth.Stop())
	fmt.Println("3 of 4 validators run")

	withQuorum := requestBitcoinPayout(t, ctx, apex, btc, user, 1_000_000)
	waitForBitcoinPayout(t, ctx, apex, withQuorum)

	require.NoError(t, third.Stop())
	fmt.Println("2 of 4 validators run")

	batchBefore, err := apex.GetLastConfirmedBatchID(cardanofw.ChainIDBitcoin)
	require.NoError(t, err)

	nonceBefore, err := apex.GetLastConfirmedTxNonce(cardanofw.ChainIDBitcoin)
	require.NoError(t, err)

	withoutQuorum := requestBitcoinPayout(t, ctx, apex, btc, user, 1_200_000)

	require.Never(t, func() bool {
		batch, batchErr := apex.GetLastConfirmedBatchID(cardanofw.ChainIDBitcoin)
		nonce, nonceErr := apex.GetLastConfirmedTxNonce(cardanofw.ChainIDBitcoin)

		return batchErr == nil && batch != batchBefore || nonceErr == nil && nonce != nonceBefore
	}, 2*time.Minute, 2*time.Second, "2 of 4 validators confirmed a request or a batch")
	requireBitcoinPayouts(t, ctx, btc, withQuorum)

	require.NoError(t, third.Start(ctx, false))
	fmt.Println("3 of 4 validators run again")

	waitForBitcoinPayout(t, ctx, apex, withoutQuorum)

	require.NoError(t, fourth.Start(ctx, false))
	time.Sleep(30 * time.Second)
	requireBitcoinPayouts(t, ctx, btc, withQuorum, withoutQuorum)
}

// Test_SkylineBitcoin_Reorg removes deposits from the chain. One that is not yet confirmed deep
// enough is never claimed when a reorg drops it, and the bridge goes on. After a reorg deeper than
// the confirmation depth the indexers of all validators stop with a critical alert, and no later
// deposit is credited until an operator steps in.
func Test_SkylineBitcoin_Reorg(t *testing.T) {
	if cardanofw.ShouldSkipE2RRedundantTests() {
		t.Skip()
	}

	const (
		apiKey        = "test_api_key"
		confirmations = 6
		fatalAlert    = "CRITICAL ALERT: the bitcoin indexer stopped with a fatal error"
	)

	ctx, cncl := context.WithCancel(context.Background())
	defer cncl()

	apex, btc := setupBitcoinSkyline(t, ctx, confirmations, 3)

	defer func() {
		require.True(t, apex.ApexBridgeProcessesRunning())
	}()

	node := btc.Node()
	dropped, credited, late := apex.Users[0], apex.Users[1], apex.Users[2]

	toPrime, err := apex.GetBridgingTokensInfo(cardanofw.ChainIDBitcoin, cardanofw.ChainIDPrime, cardanofw.BTCTokenID)
	require.NoError(t, err)

	apiURL, err := apex.GetBridgingAPI()
	require.NoError(t, err)

	deposit := func(user *cardanofw.TestApexUser, sats int64) string {
		t.Helper()

		txid, err := apex.SubmitBridgingRequest(cardanofw.SubmitBridgingRequestData{
			Context: ctx, SourceChain: cardanofw.ChainIDBitcoin, DestinationChain: cardanofw.ChainIDPrime,
			Sender: user, WeiAmount: cardanofw.SatToWei(big.NewInt(sats)), SrcTokenID: cardanofw.BTCTokenID,
			Receivers: []*cardanofw.TestApexUser{user}, TokensInfo: toPrime,
		})
		require.NoError(t, err)

		return txid
	}

	requireNotCredited := func(user *cardanofw.TestApexUser) {
		t.Helper()

		balance, err := apex.GetBalanceWithTokenName(ctx, user, cardanofw.ChainIDPrime, toPrime.DstTokenName)
		require.NoError(t, err)
		require.Zero(t, cardanofw.SetOrDefault(balance[toPrime.DstTokenName], big.NewInt(0)).Sign())
	}

	// replaceChain drops the block and everything above it, pays the coins of the user elsewhere so
	// that the dropped deposit cannot be mined again, and mines a longer chain
	replaceChain := func(block string, user *cardanofw.TestApexUser, blocks int) {
		t.Helper()

		require.NoError(t, node.Call(ctx, "invalidateblock", nil, block))

		addr, err := btcfw.NewReceiveAddress(btcfw.ScriptClassP2WPKH, btc.Config().Network)
		require.NoError(t, err)

		_, err = btc.SendRawPayment(ctx, user.BitcoinWallet.PrivateKeyHex(),
			[]btcsendtx.SendReceiver{{Addr: addr, Amount: 10_000}})
		require.NoError(t, err)

		_, err = node.Mine(ctx, blocks)
		require.NoError(t, err)
	}

	waitForBridgingAPI(t, ctx, apex, apiKey)

	// a reorg below the confirmation depth
	node.StopMiner()

	txid := deposit(dropped, 1_000_000)

	blocks, err := node.Mine(ctx, confirmations-2)
	require.NoError(t, err)

	depth, err := node.TxConfirmations(ctx, txid)
	require.NoError(t, err)
	require.EqualValues(t, confirmations-2, depth)

	time.Sleep(20 * time.Second) // the indexers see the deposit in the chain
	replaceChain(blocks[0], dropped, 2*confirmations)
	node.StartMiner(btcfw.DefaultMineInterval)

	fmt.Printf("a reorg of %d blocks dropped the deposit %s\n", confirmations-2, txid)

	// the bridge goes on: a later deposit is credited, the dropped one is not
	creditedTxid := deposit(credited, 1_500_000)
	require.NoError(t, apex.WaitForExactAmount(ctx, credited, cardanofw.ChainIDPrime,
		cardanofw.SatToWei(big.NewInt(1_500_000)), outageRetries, outageWaitTime, toPrime.DstTokenName))
	requireNotCredited(dropped)

	_, err = cardanofw.GetBridgingRequestState(ctx, fmt.Sprintf("%s/api/BridgingRequestState/Get?chainId=%s&txHash=%s",
		apiURL, cardanofw.ChainIDBitcoin, txid), apiKey)
	require.ErrorContains(t, err, fmt.Sprintf("code is %d", http.StatusNotFound))

	// a reorg deeper than the confirmation depth drops a deposit that is already credited
	node.StopMiner()

	var tx struct {
		BlockHash string `json:"blockhash"`
	}

	require.NoError(t, node.Call(ctx, "getrawtransaction", &tx, creditedTxid, 1))

	depth, err = node.TxConfirmations(ctx, creditedTxid)
	require.NoError(t, err)
	require.Greater(t, depth, int64(confirmations))

	replaceChain(tx.BlockHash, credited, int(depth)+2*confirmations)
	fmt.Printf("a reorg of %d blocks dropped the credited deposit %s\n", depth, creditedTxid)

	for i := range apex.GetValidatorsCount() {
		logPath := apex.GetValidator(t, i).GetValidatorComponentsLog()

		require.Eventually(t, func() bool {
			content, err := os.ReadFile(logPath)

			return err == nil && strings.Contains(string(content), fatalAlert)
		}, 3*time.Minute, 2*time.Second, "no critical alert in %s", logPath)
	}

	node.StartMiner(btcfw.DefaultMineInterval)
	deposit(late, 2_000_000)
	time.Sleep(2 * time.Minute)
	requireNotCredited(late)
}
