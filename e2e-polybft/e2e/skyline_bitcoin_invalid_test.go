package e2e

import (
	"bytes"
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
	"github.com/Ethernal-Tech/bitcoin-infrastructure/txbuilder"
	cardanosendtx "github.com/Ethernal-Tech/cardano-infrastructure/sendtx"
	cardanowallet "github.com/Ethernal-Tech/cardano-infrastructure/wallet"
	"github.com/btcsuite/btcd/chainhash/v2"
	"github.com/btcsuite/btcd/txscript/v2"
	"github.com/stretchr/testify/require"
)

// Test_SkylineBitcoin_InvalidScenarios pays the bridging address in every way that is not a valid
// bridging request and checks what comes back. The rule is the one of the Cardano chains (ADR-5):
// the bridge keeps the minimum bridging fee and refunds the rest to the address of the first
// input. When the rest is below the dust limit of that address there is no refund: the payment is
// ignored and its BTC stays at the bridging address.
//
// Every payment has a user and an amount of its own, so each refund tells which payment it is of.
// Nothing may be credited on Prime.
func Test_SkylineBitcoin_InvalidScenarios(t *testing.T) {
	if cardanofw.ShouldSkipE2RRedundantTests() {
		t.Skip()
	}

	const (
		apiKey           = "test_api_key"
		unknownChainID   = uint8(200)
		satsPerPrimeUnit = uint64(100)
		numRetries       = 60
		waitTime         = 10 * time.Second
	)

	ctx, cncl := context.WithCancel(context.Background())
	defer cncl()

	const userCnt = 11

	// Bitcoin Core 29 relays at most 83 bytes of OP_RETURN script, less than the oversize payload needs
	apex, btc := setupBitcoinSkyline(t, ctx, 2, userCnt, "-datacarriersize=100")

	defer func() {
		require.True(t, apex.ApexBridgeProcessesRunning())
	}()

	minFee := cardanofw.WeiToSat(btc.Config().MinBridgingFee).Uint64()
	primeID := cardanofw.ChainIDToInt(cardanofw.ChainIDPrime)

	dust, err := btcfw.ScriptClassP2TR.DustLimit() // the class of the users' addresses
	require.NoError(t, err)

	dustSats := uint64(dust)

	payloadScript := func(payload []byte) []byte {
		script, err := txscript.NewScriptBuilder().AddOp(txscript.OP_RETURN).AddData(payload).Script()
		require.NoError(t, err)

		return script
	}

	// note is the valid note of a deposit to the user on Prime, changed by the scenario
	note := func(user *cardanofw.TestApexUser, change func(n *btcsendtx.Note)) *btcsendtx.Note {
		n := &btcsendtx.Note{
			Type:        btcsendtx.TypeBridge,
			DestChainID: primeID,
			Receiver: btcsendtx.Receiver{
				Encoding: btcsendtx.EncodingCardano, Bytes: user.PrimeAddress.GetBytes(),
			},
			BridgingFee: minFee,
		}

		if change != nil {
			change(n)
		}

		return n
	}

	noteScript := func(n *btcsendtx.Note) []byte {
		script, err := btcsendtx.NoteScript(n)
		require.NoError(t, err)

		return script
	}

	encoded := func(n *btcsendtx.Note) []byte {
		payload, err := n.Encode()
		require.NoError(t, err)

		return payload
	}

	scenarios := []struct {
		name string
		// paid are the values of the outputs to the bridging address
		paid    []uint64
		script  func(user *cardanofw.TestApexUser) []byte
		ignored bool
	}{
		{
			name: "no OP_RETURN",
			paid: []uint64{100_000},
		},
		{
			name: "wrong magic",
			paid: []uint64{110_000},
			script: func(user *cardanofw.TestApexUser) []byte {
				payload := encoded(note(user, nil))
				copy(payload, "BTC")

				return payloadScript(payload)
			},
		},
		{
			name: "unknown destination chain",
			paid: []uint64{120_000},
			script: func(user *cardanofw.TestApexUser) []byte {
				return noteScript(note(user, func(n *btcsendtx.Note) { n.DestChainID = unknownChainID }))
			},
		},
		{
			name: "invalid receiver address",
			paid: []uint64{130_000},
			script: func(user *cardanofw.TestApexUser) []byte {
				return noteScript(note(user, func(n *btcsendtx.Note) {
					n.Receiver = btcsendtx.Receiver{Encoding: btcsendtx.EncodingEVM, Bytes: bytes.Repeat([]byte{0x11}, 20)}
				}))
			},
		},
		{
			// the fee of the note is high, so that what is left for the refund is above dust
			name: "amount below the minimum",
			paid: []uint64{10*minFee + satsPerPrimeUnit - 1},
			script: func(user *cardanofw.TestApexUser) []byte {
				return noteScript(note(user, func(n *btcsendtx.Note) { n.BridgingFee = 10 * minFee }))
			},
		},
		{
			name: "bridging fee below the minimum",
			paid: []uint64{140_000},
			script: func(user *cardanofw.TestApexUser) []byte {
				return noteScript(note(user, func(n *btcsendtx.Note) { n.BridgingFee = minFee - 1 }))
			},
		},
		{
			name: "two outputs to the bridging address",
			paid: []uint64{150_000, 5_000},
			script: func(user *cardanofw.TestApexUser) []byte {
				return noteScript(note(user, nil))
			},
		},
		{
			name: "oversize payload",
			paid: []uint64{160_000},
			script: func(user *cardanofw.TestApexUser) []byte {
				payload := encoded(note(user, nil))

				return payloadScript(append(payload, make([]byte, btcsendtx.MaxNoteSize+1-len(payload))...))
			},
		},
		{
			name: "smallest refund",
			paid: []uint64{minFee + dustSats},
		},
		{
			name:    "refund would be dust",
			paid:    []uint64{minFee + dustSats - 1},
			ignored: true,
		},
		{
			name: "valid request whose amount and refund are both too small",
			paid: []uint64{minFee + satsPerPrimeUnit - 1},
			script: func(user *cardanofw.TestApexUser) []byte {
				return noteScript(note(user, nil))
			},
			ignored: true,
		},
	}

	require.Len(t, scenarios, userCnt)
	waitForBridgingAPI(t, ctx, apex, apiKey)

	var (
		txids    = make([]string, len(scenarios))
		change   = make([]int64, len(scenarios)) // what the user keeps after the payment
		refunds  = make([]int64, len(scenarios))
		expected []int64 // every refund, and nothing else, is paid out
	)

	for i, scenario := range scenarios {
		user := apex.Users[i]

		var (
			receivers []btcsendtx.SendReceiver
			scripts   [][]byte
			total     uint64
		)

		for _, sats := range scenario.paid {
			receivers = append(receivers, btcsendtx.SendReceiver{Addr: btc.BridgingAddress(), Amount: sats})
			total += sats
		}

		if scenario.script != nil {
			scripts = append(scripts, scenario.script(user))
		}

		tx, err := btc.SendRawPayment(ctx, user.BitcoinWallet.PrivateKeyHex(), receivers, scripts...)
		require.NoError(t, err, scenario.name)

		txids[i] = tx.TxHash().String()

		for _, out := range tx.TxOut {
			if bytes.Equal(out.PkScript, user.BitcoinWallet.PkScript()) {
				change[i] += out.Value
			}
		}

		if !scenario.ignored {
			refunds[i] = int64(total - minFee)
			expected = append(expected, refunds[i])
		}

		fmt.Printf("%s: paid %d sat, refund expected %d sat. hash: %s\n", scenario.name, total, refunds[i], txids[i])
	}

	// until its payment is mined a user still has the whole coin, more than any expected amount
	for i, scenario := range scenarios {
		require.NoError(t, btc.Node().ConfirmTx(ctx, txids[i]), scenario.name)
	}

	for i, scenario := range scenarios {
		require.NoError(t, apex.WaitForExactAmount(ctx, apex.Users[i], cardanofw.ChainIDBitcoin,
			cardanofw.SatToWei(big.NewInt(change[i]+refunds[i])), numRetries, waitTime,
			cardanofw.BitcoinCurrencyChainSpecific), scenario.name)

		fmt.Printf("%s: done\n", scenario.name)
	}

	// an ignored payment and a payment refunded twice would only show later: wait until the bridge
	// has had time for another batch
	time.Sleep(time.Minute)

	apiURL, err := apex.GetBridgingAPI()
	require.NoError(t, err)

	wBTC, err := apex.GetBridgingTokensInfo(cardanofw.ChainIDBitcoin, cardanofw.ChainIDPrime, cardanofw.BTCTokenID)
	require.NoError(t, err)

	for i, scenario := range scenarios {
		require.Equal(t, change[i]+refunds[i], bitcoinBalanceSats(t, ctx, btc, apex.Users[i].BitcoinAddress), scenario.name)

		balance, err := apex.GetBalanceWithTokenName(ctx, apex.Users[i], cardanofw.ChainIDPrime, wBTC.DstTokenName)
		require.NoError(t, err)
		require.Zero(t, cardanofw.SetOrDefault(balance[wBTC.DstTokenName], big.NewInt(0)).Sign(),
			"%s: wBTC was credited on Prime", scenario.name)

		if !scenario.ignored {
			continue
		}

		state, err := cardanofw.GetBridgingRequestState(ctx, fmt.Sprintf(
			"%s/api/BridgingRequestState/Get?chainId=%s&txHash=%s", apiURL, cardanofw.ChainIDBitcoin, txids[i]), apiKey)

		// only a payment with a valid note is a request, and the user must see that it was refused
		if scenario.script == nil {
			require.ErrorContains(t, err, fmt.Sprintf("code is %d", http.StatusNotFound), scenario.name)
		} else {
			require.NoError(t, err, scenario.name)
			require.Equal(t, cardanofw.BridgingRequestStatusInvalidRequest, state.Status, scenario.name)
		}
	}

	spends, err := btc.BridgeSpends(ctx)
	require.NoError(t, err)

	var paid []int64
	for _, spend := range spends {
		paid = append(paid, spend.PayoutSats...)
	}

	require.ElementsMatch(t, expected, paid, "every refund is paid exactly once and nothing else is")
}

// Test_SkylineBitcoin_Refund checks where a refund goes. The payment has two inputs of different
// addresses, and the whole refund goes to the address of the first one, for every script class the
// node wallet can spend from. The second address gets nothing.
func Test_SkylineBitcoin_Refund(t *testing.T) {
	const (
		firstSats  = int64(60_000)
		secondSats = int64(50_000)
		networkFee = int64(2_000)
		numRetries = 60
		waitTime   = 10 * time.Second
	)

	ctx, cncl := context.WithCancel(context.Background())
	defer cncl()

	apex, btc := setupBitcoinSkyline(t, ctx, 2, 1)

	defer func() {
		require.True(t, apex.ApexBridgeProcessesRunning())
	}()

	node := btc.Node()
	minFee := cardanofw.WeiToSat(btc.Config().MinBridgingFee).Int64()

	type refund struct {
		class         btcfw.ScriptClass
		first, second btcfw.WalletCoin
		sats          int64
	}

	var (
		refunds  []refund
		expected []int64
	)

	for _, class := range btcfw.ScriptClasses {
		if _, ok := btcfw.WalletAddressTypes[class]; !ok {
			continue
		}

		// another amount for every class, so that a refund tells which payment it is of
		first, err := node.NewWalletCoin(ctx, class, firstSats+int64(len(refunds))*1_000)
		require.NoError(t, err)

		second, err := node.NewWalletCoin(ctx, btcfw.ScriptClassP2WPKH, secondSats)
		require.NoError(t, err)

		paid := first.Sats + second.Sats - networkFee

		txid, err := node.SendCoins(ctx, []btcfw.WalletCoin{first, second},
			[]btcfw.RawOutput{{Address: btc.BridgingAddress(), Sats: paid}})
		require.NoError(t, err)

		refunds = append(refunds, refund{class: class, first: first, second: second, sats: paid - minFee})
		expected = append(expected, paid-minFee)

		fmt.Printf("%s: paid %d sat from %s and %s. hash: %s\n", class, paid, first.Address, second.Address, txid)
	}

	require.Len(t, refunds, len(btcfw.WalletAddressTypes))

	for _, r := range refunds {
		receiver := &cardanofw.TestApexUser{HasBitcoinWallet: true, BitcoinAddress: r.first.Address}

		require.NoError(t, apex.WaitForExactAmount(ctx, receiver, cardanofw.ChainIDBitcoin,
			cardanofw.SatToWei(big.NewInt(r.sats)), numRetries, waitTime, cardanofw.BitcoinCurrencyChainSpecific), r.class)
		require.Zero(t, bitcoinBalanceSats(t, ctx, btc, r.second.Address), "%s: the second input's address was paid", r.class)

		fmt.Printf("%s: refunded %d sat to %s\n", r.class, r.sats, r.first.Address)
	}

	spends, err := btc.BridgeSpends(ctx)
	require.NoError(t, err)

	var paid []int64
	for _, spend := range spends {
		paid = append(paid, spend.PayoutSats...)
	}

	require.ElementsMatch(t, expected, paid, "every refund is paid exactly once")
}

// Test_SkylineBitcoin_RefundTryLimit makes every refund batch fail. The node never mines a transaction
// with a batch tag, so the relayer cancels each batch after some blocks and the confirmed cancel fails
// it. The refund is tried again until its try count is over the limit, and then no more: the bridge
// must not spend network fees on it forever. The payment stays at the bridging address.
func Test_SkylineBitcoin_RefundTryLimit(t *testing.T) {
	if cardanofw.ShouldSkipE2RRedundantTests() {
		t.Skip()
	}

	const (
		maxRefundTryCount = 1
		attempts          = maxRefundTryCount + 1 // the first one is not a retry
		paidSats          = uint64(100_000)
		blockInterval     = 2 * time.Second
		quietBlocks       = 60 // a retry would come well before
	)

	ctx, cncl := context.WithCancel(context.Background())
	defer cncl()

	bitcoinConfig := cardanofw.NewBitcoinChainConfig(true)
	bitcoinConfig.ConfirmationBlockCount = 2

	apex := cardanofw.SetupAndRunSkylineBridge(
		t, ctx,
		cardanofw.WithAPIKey("test_api_key"),
		cardanofw.WithBitcoinConfig(bitcoinConfig),
		cardanofw.WithBitcoinInValidatorComponents(true),
		cardanofw.WithUserCnt(1),
		cardanofw.WithCustomConfigHandlers(func(_ *cardanofw.ApexSystem, mp map[string]interface{}) {
			cardanofw.GetMapFromInterfaceKey(mp, "tryCountLimits")["maxRefundTryCount"] = maxRefundTryCount
		}, nil, nil, nil),
	)

	defer func() {
		require.True(t, apex.ApexBridgeProcessesRunning())
	}()

	btc, err := apex.GetBitcoinChain()
	require.NoError(t, err)

	waitForBridgingAPI(t, ctx, apex, "test_api_key")

	user, node := apex.Users[0], btc.Node()

	node.StopMiner() // this test mines the blocks

	payment, err := btc.SendRawPayment(ctx, user.BitcoinWallet.PrivateKeyHex(),
		[]btcsendtx.SendReceiver{{Addr: btc.BridgingAddress(), Amount: paidSats}})
	require.NoError(t, err)

	var change int64

	for _, out := range payment.TxOut {
		if bytes.Equal(out.PkScript, user.BitcoinWallet.PkScript()) {
			change += out.Value
		}
	}

	var batches []uint64

	held := map[string]bool{}

	// tryMineBlock mines a block with everything in the mempool except the batches and the children the
	// relayer adds to boost them. The block has only what is listed, so a batch that arrives meanwhile
	// stays out as well
	tryMineBlock := func() error {
		mempool, err := node.Mempool(ctx)
		if err != nil {
			return err
		}

		var mined []string

		for _, txid := range mempool {
			if held[txid] {
				continue
			}

			hash, err := chainhash.NewHashFromStr(txid)
			if err != nil {
				return err
			}

			tx, err := node.Provider().GetTx(ctx, *hash)
			if err != nil {
				return err
			}

			for _, in := range tx.TxIn {
				held[txid] = held[txid] || held[in.PreviousOutPoint.Hash.String()]
			}

			for _, out := range tx.TxOut {
				if id, ok := txbuilder.ParseBatchTag(out.PkScript); ok {
					held[txid] = true

					batches = append(batches, id)
					fmt.Printf("refund batch %d is kept out of the blocks: %s\n", id, txid)
				}
			}

			if !held[txid] {
				mined = append(mined, txid)
			}
		}

		_, err = node.MineOnly(ctx, mined)

		return err
	}

	mineBlock := func() {
		t.Helper()

		// it fails when the relayer replaces a transaction between the listing and the block
		require.Eventually(t, func() bool {
			err := tryMineBlock()
			if err != nil {
				fmt.Printf("no block, trying again: %v\n", err)
			}

			return err == nil
		}, time.Minute, 200*time.Millisecond)

		time.Sleep(blockInterval)
	}

	cancelled := func() (ids []uint64) {
		t.Helper()

		spends, err := btc.BridgeSpends(ctx)
		require.NoError(t, err)

		for _, spend := range spends {
			require.Empty(t, spend.BatchTags, "%s is a batch and must not be mined", spend.TxID)
			require.Empty(t, spend.PayoutSats, "%s pays a receiver", spend.TxID)

			ids = append(ids, spend.CancelTags...)
		}

		return ids
	}

	for start := time.Now().UTC(); len(cancelled()) < attempts; {
		require.Less(t, time.Since(start), 15*time.Minute, "the refund was not tried %d times", attempts)
		mineBlock()
	}

	for range quietBlocks {
		mineBlock()
	}

	require.Len(t, cancelled(), attempts, "the refund was tried again after its limit")
	require.Len(t, batches, attempts)

	lastBatch, err := apex.GetLastConfirmedBatchID(cardanofw.ChainIDBitcoin)
	require.NoError(t, err)
	require.EqualValues(t, attempts, lastBatch)
	require.Equal(t, change, bitcoinBalanceSats(t, ctx, btc, user.BitcoinAddress), "the user was refunded")
}

// Test_SkylineBitcoin_InvalidPayouts sends requests to Bitcoin that Bitcoin cannot pay: another token
// than wrapped BTC, and an amount that is not a whole number of satoshis (wrapped BTC has 18 decimals on
// Nexus and 9 on Solana). The
// client refuses both, so the requests go to the chains directly. The oracle must refuse them too and
// refund them on the source chain: the fraction of a satoshi is not dropped or rounded.
func Test_SkylineBitcoin_InvalidPayouts(t *testing.T) {
	if cardanofw.ShouldSkipE2RRedundantTests() {
		t.Skip()
	}

	const (
		numRetries   = 60
		waitTime     = 10 * time.Second
		notWholeSats = "wei amount is not a whole number of satoshis"
	)

	ctx, cncl := context.WithCancel(context.Background())
	defer cncl()

	bitcoinConfig := cardanofw.NewBitcoinChainConfig(true)
	bitcoinConfig.ConfirmationBlockCount = 2

	solanaConfig := cardanofw.NewSolanaChainConfig(true)
	solanaConfig.FundAmount = cardanofw.SolanaToWei(big.NewInt(10_000)) // the local faucet holds 1,000,000

	apex := cardanofw.SetupAndRunSkylineBridge(
		t, ctx,
		cardanofw.WithAPIKey("test_api_key"),
		cardanofw.WithBitcoinConfig(bitcoinConfig),
		// the tokens Nexus and Solana put on Vector: without a name for each of them the validator
		// components refuse the config
		cardanofw.WithVectorConfig(cardanofw.NewVectorChainConfig(map[uint16]string{
			cardanofw.ASOLTokenID:  cardanofw.ASOLTokenName,
			cardanofw.USDTTokenID:  cardanofw.USDTTokenName,
			cardanofw.SAP3XTokenID: cardanofw.SAP3XTokenName,
		})),
		cardanofw.WithNexusConfig(cardanofw.NewNexusChainConfig(true)),
		cardanofw.WithSolanaConfig(solanaConfig),
		cardanofw.WithBitcoinInValidatorComponents(true),
		cardanofw.WithUserCnt(1),
	)

	defer func() {
		require.True(t, apex.ApexBridgeProcessesRunning())
	}()

	btc, err := apex.GetBitcoinChain()
	require.NoError(t, err)

	waitForBridgingAPI(t, ctx, apex, "test_api_key")

	user := apex.Users[0]

	receiver, err := btcfw.NewReceiveAddress(btcfw.ScriptClassP2WPKH, btc.Config().Network)
	require.NoError(t, err)

	// a request can be refused for other reasons too, so a line of the log must have all the parts: the
	// reason and what tells the request
	requireRefusedBecause := func(t *testing.T, parts ...string) {
		t.Helper()

		content, err := os.ReadFile(apex.GetValidator(t, 0).GetValidatorComponentsLog())
		require.NoError(t, err)

		for line := range strings.SplitSeq(string(content), "\n") {
			found := true
			for _, part := range parts {
				found = found && strings.Contains(line, part)
			}

			if found {
				return
			}
		}

		require.Fail(t, "the request was not refused for the expected reason", "%q", parts)
	}

	t.Run("another token than wrapped BTC from Prime", func(t *testing.T) {
		before, err := apex.GetBalanceWithTokenName(ctx, user, cardanofw.ChainIDPrime, cardanowallet.AdaTokenName)
		require.NoError(t, err)

		bridgingAddr, err := apex.GetChainMust(t, cardanofw.ChainIDPrime).GetAddressToBridgeTo(ctx, false)
		require.NoError(t, err)

		fee := apex.GetMinBridgingFee(cardanofw.ChainIDPrime, false)
		operationFee := apex.GetMinOperationFee(cardanofw.ChainIDPrime)
		amount := new(big.Int).Mul(new(big.Int).Add(fee, operationFee), big.NewInt(10))

		metadata, err := cardanosendtx.BridgingRequestMetadata{
			BridgingTxType:     "bridge",
			DestinationChainID: cardanofw.ChainIDBitcoin,
			SenderAddr:         cardanosendtx.AddrToMetaDataAddr(user.GetAddress(cardanofw.ChainIDPrime)),
			Transactions: []cardanosendtx.BridgingRequestMetadataTransaction{{
				Address: cardanosendtx.AddrToMetaDataAddr(receiver),
				Amount:  cardanofw.WeiToDfm(amount).Uint64(),
				TokenID: cardanofw.AP3XTokenID,
			}},
			BridgingFee:  cardanofw.WeiToDfm(fee).Uint64(),
			OperationFee: cardanofw.WeiToDfm(operationFee).Uint64(),
		}.Marshal()
		require.NoError(t, err)

		// the operation fee goes to the treasury, in an output of its own
		txHash, err := apex.SubmitTx(ctx, cardanofw.ChainIDPrime, user, bridgingAddr,
			new(big.Int).Add(amount, fee), nil, metadata, operationFee)
		require.NoError(t, err)
		fmt.Printf("AP3X to Bitcoin sent. hash: %s\n", txHash)

		// the refund keeps fees only, much less than the amount
		most := before[cardanowallet.AdaTokenName]
		least := new(big.Int).Sub(most, new(big.Int).Div(amount, big.NewInt(2)))

		require.NoError(t, apex.WaitForAmountInRange(ctx, user, cardanofw.ChainIDPrime,
			least, new(big.Int).Sub(most, big.NewInt(1)), numRetries, waitTime, cardanowallet.AdaTokenName))
		requireRefusedBecause(t, fmt.Sprintf("no bridging path from source chain %s to destination chain %s with token ID %d",
			cardanofw.ChainIDPrime, cardanofw.ChainIDBitcoin, cardanofw.AP3XTokenID))
	})

	funded := cardanofw.SatToWei(big.NewInt(1_000_000))

	// fundWithWrappedBTC bridges BTC of the user to the chain and returns the name of its token there
	fundWithWrappedBTC := func(t *testing.T, chainID cardanofw.ChainID) string {
		t.Helper()

		tokens, err := apex.GetBridgingTokensInfo(cardanofw.ChainIDBitcoin, chainID, cardanofw.BTCTokenID)
		require.NoError(t, err)

		_, err = apex.SubmitBridgingRequest(cardanofw.SubmitBridgingRequestData{
			Context: ctx, SourceChain: cardanofw.ChainIDBitcoin, DestinationChain: chainID,
			Sender: user, WeiAmount: funded, SrcTokenID: cardanofw.BTCTokenID,
			Receivers: []*cardanofw.TestApexUser{user}, TokensInfo: tokens,
		})
		require.NoError(t, err)
		require.NoError(t, apex.WaitForExactAmount(ctx, user, chainID, funded, numRetries, waitTime, tokens.DstTokenName))

		return tokens.DstTokenName
	}

	t.Run("a fraction of a satoshi from Nexus", func(t *testing.T) {
		nexus, ok := apex.GetChainMust(t, cardanofw.ChainIDNexus).(*cardanofw.TestEVMChain)
		require.True(t, ok)

		wBTC := fundWithWrappedBTC(t, cardanofw.ChainIDNexus)

		privateKey, err := user.GetPrivateKey(cardanofw.ChainIDNexus)
		require.NoError(t, err)

		amount := new(big.Int).Add(cardanofw.SatToWei(big.NewInt(500_000)), big.NewInt(1))

		txHash, err := nexus.DirectBridgingRequest(
			cardanofw.ChainIDToInt(cardanofw.ChainIDBitcoin), privateKey,
			map[string]cardanofw.ReceiverAmount{receiver: {TokenID: cardanofw.WBTCTokenID, Amount: amount}},
			cardanofw.WeiToChainNativeTokenAmount(
				cardanofw.ChainIDNexus, apex.GetMinBridgingFee(cardanofw.ChainIDNexus, true)),
			apex.GetMinOperationFee(cardanofw.ChainIDNexus), wBTC)
		require.NoError(t, err)
		fmt.Printf("500000 sat and 1 wei to Bitcoin sent. hash: %s\n", txHash)

		// the request takes the tokens at once, the refund brings all of them back
		balance, err := apex.GetBalanceWithTokenName(ctx, user, cardanofw.ChainIDNexus, wBTC)
		require.NoError(t, err)
		require.Equal(t, new(big.Int).Sub(funded, amount), balance[wBTC])

		require.NoError(t, apex.WaitForExactAmount(
			ctx, user, cardanofw.ChainIDNexus, funded, numRetries, waitTime, wBTC))
		requireRefusedBecause(t, notWholeSats, amount.String())
	})

	t.Run("a fraction of a satoshi from Solana", func(t *testing.T) {
		wBTC := fundWithWrappedBTC(t, cardanofw.ChainIDSolana)

		// 0.1 sat, the smallest unit of the token on Solana, is 10^9 wei
		amount := new(big.Int).Add(cardanofw.SatToWei(big.NewInt(500_000)), big.NewInt(1_000_000_000))

		// it does not go through the client, which would refuse the amount
		txHash, err := apex.GetChainMust(t, cardanofw.ChainIDSolana).BridgingRequest(cardanofw.BridgingRequestParams{
			Ctx: ctx, DestChainID: cardanofw.ChainIDBitcoin,
			PrivateKey:   user.SolanaWallet.PrivateKey.String(),
			Receivers:    map[string]cardanofw.ReceiverAmount{receiver: {TokenID: cardanofw.WBTCTokenID, Amount: amount}},
			FeeAmount:    solanaConfig.MinBridgingFee,
			OperationFee: solanaConfig.MinOperationFee,
		})
		require.NoError(t, err)
		fmt.Printf("500000.1 sat to Bitcoin sent. hash: %s\n", txHash)

		balance, err := apex.GetBalanceWithTokenName(ctx, user, cardanofw.ChainIDSolana, wBTC)
		require.NoError(t, err)
		require.Equal(t, new(big.Int).Sub(funded, amount), balance[wBTC])

		require.NoError(t, apex.WaitForExactAmount(
			ctx, user, cardanofw.ChainIDSolana, funded, numRetries, waitTime, wBTC))
		requireRefusedBecause(t, notWholeSats, "5000001") // in units of 0.1 sat
	})

	require.Zero(t, bitcoinBalanceSats(t, ctx, btc, receiver))

	spends, err := btc.BridgeSpends(ctx)
	require.NoError(t, err)
	require.Empty(t, spends, "Bitcoin paid a request that must be refused")
}
