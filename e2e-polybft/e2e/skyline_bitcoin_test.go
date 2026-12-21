package e2e

import (
	"bytes"
	"context"
	"fmt"
	"math/big"
	"strings"
	"testing"
	"time"

	"github.com/0xPolygon/polygon-edge/e2e-polybft/btcfw"
	"github.com/0xPolygon/polygon-edge/e2e-polybft/cardanofw"
	"github.com/0xPolygon/polygon-edge/e2e-polybft/e2ehelper"
	btccommon "github.com/Ethernal-Tech/bitcoin-infrastructure/common"
	btcprovider "github.com/Ethernal-Tech/bitcoin-infrastructure/provider"
	btcsendtx "github.com/Ethernal-Tech/bitcoin-infrastructure/sendtx"
	btcwallet "github.com/Ethernal-Tech/bitcoin-infrastructure/wallet"
	"github.com/btcsuite/btcd/chainhash/v2"
	"github.com/btcsuite/btcd/txscript/v2"
	"github.com/stretchr/testify/require"
)

// To run the Bitcoin tests you need a bitcoind binary (Bitcoin Core 29 or newer: TRUC transactions
// need it). Point BITCOIND_BINARY at it, or put it on PATH. See e2e-polybft/btcfw/README.md for the
// other tools every Skyline test needs.

// Test_SkylineBitcoin_Framework starts the Skyline system next to a Bitcoin regtest chain and
// checks what the framework offers before the validator components can bridge Bitcoin (AD-1278):
// the chain is registered with the validators' real Bitcoin keys, the bridging and the fee address
// are derived from the keys on Blade, and a SKY deposit confirms on regtest.
func Test_SkylineBitcoin_Framework(t *testing.T) {
	const confirmations = 2

	ctx, cncl := context.WithCancel(context.Background())
	defer cncl()

	bitcoinConfig := cardanofw.NewBitcoinChainConfig(true)
	bitcoinConfig.ConfirmationBlockCount = confirmations

	apex := cardanofw.SetupAndRunSkylineBridge(
		t, ctx,
		cardanofw.WithAPIKey("test_api_key"),
		cardanofw.WithBitcoinConfig(bitcoinConfig),
		cardanofw.WithUserCnt(1),
	)

	defer func() {
		require.True(t, apex.ApexBridgeProcessesRunning())
	}()

	btc, err := apex.GetBitcoinChain()
	require.NoError(t, err)

	node := btc.Node()
	require.NotNil(t, node)

	t.Run("validators keys are stored on blade", func(t *testing.T) {
		local := btc.LocalValidatorKeys()
		require.Len(t, local, apex.GetValidatorsCount())

		registered, err := btc.RegisteredValidatorKeys(apex.GetBridgeDefaultJSONRPCAddr())
		require.NoError(t, err)
		require.Len(t, registered, apex.GetValidatorsCount(), "every validator registers its keys")

		for id, keys := range local {
			require.Contains(t, registered, keys, "validator %d keys are not on Blade", id)
		}
	})

	var (
		bridgeScript []byte
		bridgeAddr   string
	)

	t.Run("bridging and fee addresses", func(t *testing.T) {
		registered, err := btc.RegisteredValidatorKeys(apex.GetBridgeDefaultJSONRPCAddr())
		require.NoError(t, err)

		scripts, err := btcfw.DeriveBridgeScripts(registered)
		require.NoError(t, err)

		var feeAddr string

		bridgeAddr, feeAddr, err = scripts.Addresses(btccommon.NetworkRegtest)
		require.NoError(t, err)
		require.Equal(t, btc.BridgingAddress(), bridgeAddr)
		require.Equal(t, btc.FeeAddress(), feeAddr)
		require.NotEqual(t, bridgeAddr, feeAddr)

		require.Equal(t, btcwallet.Threshold(len(registered)), scripts.Bridge.K())
		require.Equal(t, len(registered), scripts.Bridge.N())

		for _, addr := range []string{bridgeAddr, feeAddr} {
			require.True(t, strings.HasPrefix(addr, "bcrt1p"), "%s is not a regtest taproot address", addr)

			pkScript, err := btcwallet.PkScriptFromAddress(addr, btccommon.NetworkRegtest)
			require.NoError(t, err)
			require.Len(t, pkScript, 34) // OP_1 <32 byte output key>
		}

		bridgeScript = scripts.Bridge.PkScript()
	})

	user := apex.Users[0]

	t.Run("regtest user is funded", func(t *testing.T) {
		balance, err := apex.GetBalance(ctx, user, cardanofw.ChainIDBitcoin)
		require.NoError(t, err)
		require.Zero(t, cardanofw.SatToWei(big.NewInt(bitcoinConfig.PremineSats)).Cmp(balance["lovelace"]),
			"user balance %s", balance["lovelace"])
	})

	t.Run("SKY deposit confirms", func(t *testing.T) {
		const (
			amount       = uint64(100_000)
			bridgingFee  = uint64(1_000)
			operationFee = uint64(500)
		)

		// the sub-tests above set these
		require.NotEmpty(t, bridgeAddr)
		require.NotEmpty(t, bridgeScript)

		provider := node.Provider()
		sender := user.BitcoinWallet

		// the framework's own deposit path: the deposit goes to Prime, the receiver is the user's
		// Prime address, and the user's Bitcoin key signs it
		txidStr, err := btc.BridgingRequest(cardanofw.BridgingRequestParams{
			Ctx:         ctx,
			DestChainID: cardanofw.ChainIDPrime,
			PrivateKey:  sender.PrivateKeyHex(),
			Receivers: map[string]cardanofw.ReceiverAmount{
				user.PrimeAddress.String(): {Amount: cardanofw.SatToWei(new(big.Int).SetUint64(amount))},
			},
			FeeAmount:    cardanofw.SatToWei(new(big.Int).SetUint64(bridgingFee)),
			OperationFee: cardanofw.SatToWei(new(big.Int).SetUint64(operationFee)),
		})
		require.NoError(t, err)

		txid, err := chainhash.NewHashFromStr(txidStr)
		require.NoError(t, err)

		// the background miner confirms it; wait until it is in a block
		require.Eventually(t, func() bool {
			status, err := provider.GetTxStatus(ctx, *txid)

			return err == nil && status.State == btcprovider.TxStateConfirmed
		}, time.Minute, time.Second, "deposit %s is not mined", txid)

		// and have it as deep as the oracle waits for
		_, err = node.Mine(ctx, confirmations)
		require.NoError(t, err)

		confs, err := node.TxConfirmations(ctx, txidStr)
		require.NoError(t, err)
		require.GreaterOrEqual(t, confs, int64(confirmations+1))

		mined, err := provider.GetTx(ctx, *txid)
		require.NoError(t, err)

		prev, err := provider.GetTx(ctx, mined.TxIn[0].PreviousOutPoint.Hash)
		require.NoError(t, err)

		deposit, err := btcsendtx.ParseDeposit(
			mined, [][]byte{bridgeScript}, prev.TxOut[mined.TxIn[0].PreviousOutPoint.Index].PkScript)
		require.NoError(t, err)

		require.Equal(t, btcsendtx.TypeBridge, deposit.Note.Type)
		require.EqualValues(t, cardanofw.ChainIDToInt(cardanofw.ChainIDPrime), deposit.Note.DestChainID)
		require.Equal(t, btcsendtx.EncodingCardano, deposit.Note.Receiver.Encoding)
		require.Equal(t, user.PrimeAddress.GetBytes(), deposit.Note.Receiver.Bytes)
		require.EqualValues(t, bridgingFee, deposit.Note.BridgingFee)
		require.EqualValues(t, operationFee, deposit.Note.OperationFee)
		require.EqualValues(t, amount+bridgingFee+operationFee, deposit.Value)
		require.EqualValues(t, amount, deposit.BridgedAmount)
		require.Equal(t, sender.PkScript(), deposit.RefundScript)
		require.Equal(t, mined.TxOut[deposit.BridgeOutput].PkScript, bridgeScript)

		// the bridging address now holds the deposit
		utxos, err := provider.GetUtxos(ctx, bridgeAddr)
		require.NoError(t, err)
		require.Len(t, utxos, 1)
		require.EqualValues(t, deposit.Value, utxos[0].Value)
	})

	t.Run("plain transfer with metadata", func(t *testing.T) {
		const sendSats = int64(50_000)

		adminKey, err := btc.GetAdminPrivateKey()
		require.NoError(t, err)

		admin, err := btcfw.NewWalletFromHex(adminKey, btccommon.NetworkRegtest)
		require.NoError(t, err)

		metadata := []byte("AD-1283 e2e metadata")

		txidStr, err := btc.SendTx(ctx, user.BitcoinWallet.PrivateKeyHex(), metadata,
			[]cardanofw.GenericTxReceiver{{Addr: admin.Address(), Amount: cardanofw.SatToWei(big.NewInt(sendSats))}}, 0)
		require.NoError(t, err)

		require.NoError(t, node.ConfirmTx(ctx, txidStr))

		txid, err := chainhash.NewHashFromStr(txidStr)
		require.NoError(t, err)

		mined, err := node.Provider().GetTx(ctx, *txid)
		require.NoError(t, err)

		var paidAdmin, hasData bool

		for _, out := range mined.TxOut {
			switch {
			case bytes.Equal(out.PkScript, admin.PkScript()) && out.Value == sendSats:
				paidAdmin = true
			case len(out.PkScript) > 0 && out.PkScript[0] == txscript.OP_RETURN:
				require.Zero(t, out.Value)
				require.Contains(t, string(out.PkScript), string(metadata))

				hasData = true
			}
		}

		require.True(t, paidAdmin, "no output pays %d sat to the admin address", sendSats)
		require.True(t, hasData, "no OP_RETURN output with the metadata")
	})

	t.Run("manual mining and mempool fill", func(t *testing.T) {
		require.True(t, node.MinerRunning())

		node.StopMiner()
		require.False(t, node.MinerRunning())

		before, err := node.BlockCount(ctx)
		require.NoError(t, err)

		_, err = node.Mine(ctx, 3)
		require.NoError(t, err)

		after, err := node.BlockCount(ctx)
		require.NoError(t, err)
		require.EqualValues(t, before+3, after, "no block is mined while the miner is stopped")

		const filler = 3

		txids, err := node.FillMempool(ctx, filler, 0)
		require.NoError(t, err)
		require.Len(t, txids, filler)

		size, err := node.MempoolSize(ctx)
		require.NoError(t, err)
		require.GreaterOrEqual(t, size, filler)

		_, err = node.Mine(ctx, 1)
		require.NoError(t, err)

		size, err = node.MempoolSize(ctx)
		require.NoError(t, err)
		require.Zero(t, size)

		node.StartMiner(btcfw.DefaultMineInterval)
		require.True(t, node.MinerRunning())
	})
}

// Test_SkylineBitcoin_PrimeRoundTrip bridges BTC from Bitcoin to wBTC on Prime and back, with the
// Bitcoin oracle, batcher and relayer running in the validator components:
//   - Bitcoin -> Prime: a SKY deposit to the bridging address mints wBTC to the user on Prime;
//   - Prime -> Bitcoin: the user burns that wBTC on Prime, and a Bitcoin batch pays the BTC to the
//     user's Bitcoin address.
//
// Each direction waits for the receiver's balance to grow by exactly the bridged amount.
func Test_SkylineBitcoin_PrimeRoundTrip(t *testing.T) {
	// wBTC has 6 decimals on Prime, so one wBTC unit is 100 sat; the amount is a whole number of
	// them and nothing is rounded away
	const amountSats = int64(1_000_000) // 0.01 BTC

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
	)

	defer func() {
		require.True(t, apex.ApexBridgeProcessesRunning())
	}()

	user := apex.Users[0]
	amount := cardanofw.SatToWei(big.NewInt(amountSats))

	t.Run("Bitcoin -> Prime", func(t *testing.T) {
		e2ehelper.ExecuteSingleBridging(
			t, ctx, apex, user, user, cardanofw.ChainIDBitcoin, cardanofw.ChainIDPrime, amount,
			cardanofw.BTCTokenID, true)
	})

	t.Run("Prime -> Bitcoin", func(t *testing.T) {
		e2ehelper.ExecuteSingleBridging(
			t, ctx, apex, user, user, cardanofw.ChainIDPrime, cardanofw.ChainIDBitcoin, amount,
			cardanofw.WBTCTokenID, true)
	})
}

// Test_SkylineBitcoin_ValidScenarios bridges valid amounts between Bitcoin and Prime and checks
// that each receiver is credited exactly what the bridge rules promise:
//   - Bitcoin -> Prime, the minimum: 100 sat, one unit of wBTC on Prime (6 decimals), the smallest
//     coloured coin amount Prime accepts;
//   - Bitcoin -> Prime, the rounding of a Cardano chain: the amount is rounded down to a whole
//     100 sat and the remainder goes to the bridging fee, so the receiver gets the rounded amount;
//   - Bitcoin -> Prime, a large amount: the deposit pays exactly the per-transfer cap;
//   - Prime -> Bitcoin, the large amount back;
//   - Prime -> Bitcoin, one payout to a new address of every receiver script class (P2PKH, P2SH,
//     P2WPKH, P2WSH, P2TR) at its dust limit. Prime sends whole units of 100 sat, so the payout is
//     the dust limit rounded up to 100 sat: 600, 600, 300, 400 and 400 sat.
//
// It runs with the production 6 confirmations.
func Test_SkylineBitcoin_ValidScenarios(t *testing.T) {
	const (
		satsPerPrimeUnit = int64(100) // one unit of wBTC on Prime
		minAmountSats    = satsPerPrimeUnit
		roundedSats      = int64(1_000_000)
		remainderSats    = int64(99) // below one Prime unit, so it is never credited
	)

	ctx, cncl := context.WithCancel(context.Background())
	defer cncl()

	bitcoinConfig := cardanofw.NewBitcoinChainConfig(true)
	bitcoinConfig.ConfirmationBlockCount = 6
	// the user deposits up to the per-transfer cap (1 BTC) on top of the smaller amounts
	bitcoinConfig.PremineSats = 200_000_000

	apex := cardanofw.SetupAndRunSkylineBridge(
		t, ctx,
		cardanofw.WithAPIKey("test_api_key"),
		cardanofw.WithBitcoinConfig(bitcoinConfig),
		cardanofw.WithBitcoinInValidatorComponents(true),
		cardanofw.WithUserCnt(1),
	)

	defer func() {
		require.True(t, apex.ApexBridgeProcessesRunning())
	}()

	user := apex.Users[0]
	sats := func(v int64) *big.Int { return cardanofw.SatToWei(big.NewInt(v)) }

	// a deposit pays the amount, the minimum bridging fee and the minimum operation fee; the cap
	// is on that sum
	feesSats := cardanofw.WeiToSat(bitcoinConfig.MinBridgingFee).Int64() +
		cardanofw.WeiToSat(bitcoinConfig.MinOperationFee).Int64()
	largeSats := int64(bitcoinConfig.MaxAmountAllowedToBridgeSats) - feesSats

	require.Zero(t, largeSats%satsPerPrimeUnit, "the large amount must not be rounded on Prime")

	t.Run("Bitcoin -> Prime minimum amount", func(t *testing.T) {
		e2ehelper.ExecuteSingleBridging(
			t, ctx, apex, user, user, cardanofw.ChainIDBitcoin, cardanofw.ChainIDPrime, sats(minAmountSats),
			cardanofw.BTCTokenID, true)
	})

	t.Run("Bitcoin -> Prime amount rounded down to 100 sat", func(t *testing.T) {
		tokensInfo, err := apex.GetBridgingTokensInfo(cardanofw.ChainIDBitcoin, cardanofw.ChainIDPrime, cardanofw.BTCTokenID)
		require.NoError(t, err)

		before, err := apex.GetBalanceWithTokenName(ctx, user, cardanofw.ChainIDPrime, tokensInfo.DstTokenName)
		require.NoError(t, err)

		prev := cardanofw.SetOrDefault(before[tokensInfo.DstTokenName], big.NewInt(0))

		txHash, err := apex.SubmitBridgingRequest(cardanofw.SubmitBridgingRequestData{
			Context:          ctx,
			SourceChain:      cardanofw.ChainIDBitcoin,
			DestinationChain: cardanofw.ChainIDPrime,
			Sender:           user,
			WeiAmount:        sats(roundedSats + remainderSats),
			SrcTokenID:       cardanofw.BTCTokenID,
			Receivers:        []*cardanofw.TestApexUser{user},
			TokensInfo:       tokensInfo,
		})
		require.NoError(t, err)

		fmt.Printf("Deposit of %d sat sent. hash: %s\n", roundedSats+remainderSats, txHash)

		// exactly the rounded amount: WaitForExactAmount fails when the balance passes it, so a
		// credited remainder fails the test (the wait is the one ExecuteSingleBridging uses)
		err = apex.WaitForExactAmount(ctx, user, cardanofw.ChainIDPrime, new(big.Int).Add(prev, sats(roundedSats)),
			100, 10*time.Second, tokensInfo.DstTokenName)
		require.NoError(t, err)
	})

	t.Run("Bitcoin -> Prime amount at the per-transfer cap", func(t *testing.T) {
		e2ehelper.ExecuteSingleBridging(
			t, ctx, apex, user, user, cardanofw.ChainIDBitcoin, cardanofw.ChainIDPrime, sats(largeSats),
			cardanofw.BTCTokenID, true)
	})

	t.Run("Prime -> Bitcoin large amount", func(t *testing.T) {
		e2ehelper.ExecuteSingleBridging(
			t, ctx, apex, user, user, cardanofw.ChainIDPrime, cardanofw.ChainIDBitcoin, sats(largeSats),
			cardanofw.WBTCTokenID, true)
	})

	for _, class := range btcfw.ScriptClasses {
		t.Run(fmt.Sprintf("Prime -> Bitcoin %s receiver at its dust limit", class), func(t *testing.T) {
			dust, err := class.DustLimit()
			require.NoError(t, err)

			// the smallest amount Prime can send that is not below the dust limit
			amountSats := (dust + satsPerPrimeUnit - 1) / satsPerPrimeUnit * satsPerPrimeUnit

			addr, err := btcfw.NewReceiveAddress(class, bitcoinConfig.Network)
			require.NoError(t, err)

			fmt.Printf("%s receiver %s, dust limit %d sat, amount %d sat\n", class, addr, dust, amountSats)

			// the receiver only receives: it needs an address, not a key
			receiver := &cardanofw.TestApexUser{HasBitcoinWallet: true, BitcoinAddress: addr}

			e2ehelper.ExecuteSingleBridging(
				t, ctx, apex, user, receiver, cardanofw.ChainIDPrime, cardanofw.ChainIDBitcoin, sats(amountSats),
				cardanofw.WBTCTokenID, true)
		})
	}
}
