package e2e

import (
	"bytes"
	"context"
	"fmt"
	"math/big"
	"net/http"
	"testing"
	"time"

	"github.com/0xPolygon/polygon-edge/e2e-polybft/btcfw"
	"github.com/0xPolygon/polygon-edge/e2e-polybft/cardanofw"
	btcsendtx "github.com/Ethernal-Tech/bitcoin-infrastructure/sendtx"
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

	apex, btc := setupBitcoinSkyline(t, ctx, 2, userCnt)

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
