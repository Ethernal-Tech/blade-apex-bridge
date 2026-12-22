package e2e

import (
	"context"
	"fmt"
	"math/big"
	"net/http"
	"testing"
	"time"

	"github.com/0xPolygon/polygon-edge/e2e-polybft/btcfw"
	"github.com/0xPolygon/polygon-edge/e2e-polybft/cardanofw"
	"github.com/0xPolygon/polygon-edge/types"
	btcsendtx "github.com/Ethernal-Tech/bitcoin-infrastructure/sendtx"
	"github.com/Ethernal-Tech/bitcoin-infrastructure/txbuilder"
	"github.com/stretchr/testify/require"
)

// Test_SkylineBitcoin_NoTimeBasedFailure leaves a submitted batch unconfirmed for much longer than
// any TTL of the other chains. Only a confirmed conflicting transaction can fail a Bitcoin batch, so
// time alone must change nothing: the request stays in progress, there is no refund on Prime and no
// new batch. Once blocks come again, the same transaction pays the receiver.
func Test_SkylineBitcoin_NoTimeBasedFailure(t *testing.T) {
	if cardanofw.ShouldSkipE2RRedundantTests() {
		t.Skip()
	}

	const (
		apiKey     = "test_api_key"
		fundedSats = int64(5_000_000)
		payoutSats = int64(1_000_000)
		stuckFor   = 10 * time.Minute
	)

	ctx, cncl := context.WithCancel(context.Background())
	defer cncl()

	apex, btc := setupBitcoinSkyline(t, ctx, 2, 1)

	defer func() {
		require.True(t, apex.ApexBridgeProcessesRunning())
	}()

	user, node := apex.Users[0], btc.Node()

	bridgeToPrime(t, ctx, apex, user, fundedSats)

	apiURL, err := apex.GetBridgingAPI()
	require.NoError(t, err)

	node.StopMiner()

	payout := requestBitcoinPayout(t, ctx, apex, btc, user, payoutSats)
	mempool := func() (txids []string) {
		t.Helper()
		require.NoError(t, node.Call(ctx, "getrawmempool", &txids))

		return txids
	}

	var stuck []string

	require.Eventually(t, func() bool {
		stuck = mempool()

		return len(stuck) > 0
	}, 10*time.Minute, time.Second, "the relayer has not submitted the batch")
	require.Len(t, stuck, 1)

	batchID, err := apex.GetLastConfirmedBatchID(cardanofw.ChainIDBitcoin)
	require.NoError(t, err)

	wBTC, err := apex.GetBridgingTokensInfo(cardanofw.ChainIDPrime, cardanofw.ChainIDBitcoin, cardanofw.WBTCTokenID)
	require.NoError(t, err)

	left, err := apex.GetBalanceWithTokenName(ctx, user, cardanofw.ChainIDPrime, wBTC.SrcTokenName)
	require.NoError(t, err)

	fmt.Printf("batch %d is stuck in the mempool: %s\n", batchID, stuck[0])

	stateURL := fmt.Sprintf("%s/api/BridgingRequestState/Get?chainId=%s&txHash=%s",
		apiURL, cardanofw.ChainIDPrime, payout.txHash)

	for start := time.Now().UTC(); time.Since(start) < stuckFor; time.Sleep(10 * time.Second) {
		state, err := cardanofw.GetBridgingRequestState(ctx, stateURL, apiKey)
		require.NoError(t, err)
		require.Contains(t, []string{cardanofw.BatchStateIncludedInBatch, cardanofw.BatchStateSubmittedToDestination},
			state.Status, "after %s", time.Since(start))
		require.Equal(t, stuck, mempool())

		id, err := apex.GetLastConfirmedBatchID(cardanofw.ChainIDBitcoin)
		require.NoError(t, err)
		require.Equal(t, batchID, id, "a new batch was made after %s", time.Since(start))
	}

	balance, err := apex.GetBalanceWithTokenName(ctx, user, cardanofw.ChainIDPrime, wBTC.SrcTokenName)
	require.NoError(t, err)
	require.Equal(t, left[wBTC.SrcTokenName], balance[wBTC.SrcTokenName], "the request was refunded")

	node.StartMiner(btcfw.DefaultMineInterval)
	waitForBitcoinPayout(t, ctx, apex, payout)
	requireBitcoinPayouts(t, ctx, btc, payout)

	confirmations, err := node.TxConfirmations(ctx, stuck[0])
	require.NoError(t, err)
	require.Positive(t, confirmations, "another transaction than the stuck one paid the receiver")
}

// Test_SkylineBitcoin_SecurityTesting attacks the bridge from the outside (a SKY note that pays
// somebody else, a forged batch tag, dust on the bridging address, the replay of an old batch) and
// from the inside (a validator that sends Blade garbage signatures, or those of another one). None of it may
// move money, and the bridge keeps paying out.
func Test_SkylineBitcoin_SecurityTesting(t *testing.T) {
	if cardanofw.ShouldSkipE2RRedundantTests() {
		t.Skip()
	}

	const (
		apiKey       = "test_api_key"
		dustPayments = 20
		dustSats     = int64(600)
		taggedSats   = int64(100_000)
		// the selector of the InvalidSignature() error of the bridge contracts
		invalidSignature = "0x8baa579f"
	)

	ctx, cncl := context.WithCancel(context.Background())
	defer cncl()

	apex, btc := setupBitcoinSkyline(t, ctx, 2, 3)

	defer func() {
		require.True(t, apex.ApexBridgeProcessesRunning())
	}()

	node := btc.Node()
	user, forger, tagger := apex.Users[0], apex.Users[1], apex.Users[2]
	minFee := cardanofw.WeiToSat(btc.Config().MinBridgingFee).Int64()

	bridgeToPrime(t, ctx, apex, user, 10_000_000)

	// a valid SKY note in a transaction that does not pay the bridge
	other, err := btcfw.NewReceiveAddress(btcfw.ScriptClassP2WPKH, btc.Config().Network)
	require.NoError(t, err)

	note, err := btcsendtx.NoteScript(&btcsendtx.Note{
		Type:        btcsendtx.TypeBridge,
		DestChainID: cardanofw.ChainIDToInt(cardanofw.ChainIDPrime),
		Receiver:    btcsendtx.Receiver{Encoding: btcsendtx.EncodingCardano, Bytes: forger.PrimeAddress.GetBytes()},
		BridgingFee: uint64(minFee),
	})
	require.NoError(t, err)

	forged, err := btc.SendRawPayment(ctx, forger.BitcoinWallet.PrivateKeyHex(),
		[]btcsendtx.SendReceiver{{Addr: other, Amount: 1_000_000}}, note)
	require.NoError(t, err)

	// the tag of the next batch in a payment to the bridge: it must not settle that batch, and it is
	// refunded like any payment without a valid note
	batchID, err := apex.GetLastConfirmedBatchID(cardanofw.ChainIDBitcoin)
	require.NoError(t, err)

	_, err = btc.SendRawPayment(ctx, tagger.BitcoinWallet.PrivateKeyHex(),
		[]btcsendtx.SendReceiver{{Addr: btc.BridgingAddress(), Amount: uint64(taggedSats)}},
		txbuilder.BatchTagScript(batchID+1))
	require.NoError(t, err)

	refund := bitcoinPayout{sats: taggedSats - minFee}

	for range dustPayments {
		_, err := node.Send(ctx, btc.BridgingAddress(), dustSats, btc.Config().DepositFeeRate)
		require.NoError(t, err)
	}

	first := requestBitcoinPayout(t, ctx, apex, btc, user, 1_000_000)
	waitForBitcoinPayout(t, ctx, apex, first)
	fmt.Println("paid out after the forged notes and the dust")

	require.Eventually(t, func() bool {
		spends, err := btc.BridgeSpends(ctx)
		if err != nil {
			return false
		}

		paid := 0
		for _, spend := range spends {
			paid += len(spend.PayoutSats)
		}

		return paid >= 2
	}, 5*time.Minute, 5*time.Second, "the payment with the batch tag was not refunded")
	requireBitcoinPayouts(t, ctx, btc, first, refund)

	// the replay of every settled batch
	spends, err := btc.BridgeSpends(ctx)
	require.NoError(t, err)

	for _, spend := range spends {
		var raw string

		require.NoError(t, node.Call(ctx, "getrawtransaction", &raw, spend.TxID))
		require.Error(t, node.Call(ctx, "sendrawtransaction", nil, raw), "Bitcoin accepted batch %s again", spend.TxID)
	}

	// the fourth validator turns bad. Its components get keys that are not in the bridge address, so
	// they still vote on claims but cannot sign a batch. With the third one stopped, a batch has two
	// valid signatures of the three it needs, and the fourth sends Blade a garbage and a stolen one
	third, fourth := apex.GetValidator(t, 2), apex.GetValidator(t, 3)
	registered := btc.LocalValidatorKeys()[fourth.ID]

	require.NoError(t, fourth.Stop())
	require.NoError(t, fourth.ReplaceBitcoinWallet(cardanofw.ChainIDBitcoin, registered))
	require.NoError(t, fourth.Start(ctx, false))

	nonce, err := apex.GetLastConfirmedTxNonce(cardanofw.ChainIDBitcoin)
	require.NoError(t, err)

	batchID, err = apex.GetLastConfirmedBatchID(cardanofw.ChainIDBitcoin)
	require.NoError(t, err)

	block, err := apex.GetBridgeNode(t, 0).JSONRPC().BlockNumber()
	require.NoError(t, err)

	require.NoError(t, third.Stop())

	second := requestBitcoinPayout(t, ctx, apex, btc, user, 1_200_000)

	require.Eventually(t, func() bool {
		got, err := apex.GetLastConfirmedTxNonce(cardanofw.ChainIDBitcoin)

		return err == nil && got == nonce+1
	}, 5*time.Minute, 2*time.Second, "the request is not confirmed on Blade")

	require.NoError(t, fourth.Stop())

	var votes []cardanofw.BitcoinBatchVote

	require.Eventually(t, func() bool {
		votes, err = apex.GetBitcoinBatchVotes(block)

		return err == nil && len(votes) > 0
	}, 5*time.Minute, 2*time.Second, "no validator has voted for the batch")

	honest := votes[len(votes)-1]
	attacker, err := fourth.Address()
	require.NoError(t, err)
	require.NotEqual(t, attacker, honest.From)

	garbage, err := honest.Garbage(registered)
	require.NoError(t, err)

	// the same vote is fine from the validator that has signed it, so only the signatures are refused
	require.NoError(t, apex.CheckBitcoinBatchVote(honest.From, honest))

	for name, vote := range map[string]cardanofw.BitcoinBatchVote{"garbage": garbage, "stolen": honest} {
		refused := apex.CheckBitcoinBatchVote(attacker, vote)
		require.ErrorContains(t, refused, invalidSignature, "Blade must refuse the %s signature", name)

		receipt, err := apex.SendBitcoinBatchVote(fourth, vote)
		require.NoError(t, err)
		require.EqualValues(t, types.ReceiptFailed, receipt.Status, "Blade accepted the %s signature", name)
		fmt.Printf("%s signature refused: %v\n", name, refused)
	}

	require.Never(t, func() bool {
		id, err := apex.GetLastConfirmedBatchID(cardanofw.ChainIDBitcoin)

		return err == nil && id != batchID
	}, 2*time.Minute, 2*time.Second, "a bad signature completed the quorum")
	fmt.Println("two valid signatures and the bad ones make no batch")

	require.NoError(t, third.Start(ctx, false))
	waitForBitcoinPayout(t, ctx, apex, second)
	fmt.Println("three valid signatures do")
	require.NoError(t, fourth.Start(ctx, false))

	time.Sleep(30 * time.Second)
	requireBitcoinPayouts(t, ctx, btc, first, refund, second)

	// the forged note was never a request
	apiURL, err := apex.GetBridgingAPI()
	require.NoError(t, err)

	_, err = cardanofw.GetBridgingRequestState(ctx, fmt.Sprintf("%s/api/BridgingRequestState/Get?chainId=%s&txHash=%s",
		apiURL, cardanofw.ChainIDBitcoin, forged.TxHash()), apiKey)
	require.ErrorContains(t, err, fmt.Sprintf("code is %d", http.StatusNotFound))

	wBTC, err := apex.GetBridgingTokensInfo(cardanofw.ChainIDBitcoin, cardanofw.ChainIDPrime, cardanofw.BTCTokenID)
	require.NoError(t, err)

	balance, err := apex.GetBalanceWithTokenName(ctx, forger, cardanofw.ChainIDPrime, wBTC.DstTokenName)
	require.NoError(t, err)
	require.Zero(t, cardanofw.SetOrDefault(balance[wBTC.DstTokenName], big.NewInt(0)).Sign())
}
