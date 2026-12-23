package e2e

import (
	"bytes"
	"context"
	"fmt"
	"math/big"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/0xPolygon/polygon-edge/e2e-polybft/btcfw"
	"github.com/0xPolygon/polygon-edge/e2e-polybft/cardanofw"
	"github.com/0xPolygon/polygon-edge/e2e-polybft/e2ehelper"
	btccommon "github.com/Ethernal-Tech/bitcoin-infrastructure/common"
	btcprovider "github.com/Ethernal-Tech/bitcoin-infrastructure/provider"
	btcsendtx "github.com/Ethernal-Tech/bitcoin-infrastructure/sendtx"
	"github.com/Ethernal-Tech/bitcoin-infrastructure/txbuilder"
	btcwallet "github.com/Ethernal-Tech/bitcoin-infrastructure/wallet"
	cardanowallet "github.com/Ethernal-Tech/cardano-infrastructure/wallet"
	"github.com/btcsuite/btcd/chainhash/v2"
	"github.com/btcsuite/btcd/txscript/v2"
	"github.com/btcsuite/btcd/wire/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sync/errgroup"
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
	if cardanofw.ShouldSkipE2RRedundantTests() {
		t.Skip()
	}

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
		bridgeBitcoinToPrimeRounded(t, ctx, apex, user, roundedSats+remainderSats)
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

// setupBitcoinSkyline starts the Skyline system with Prime and Bitcoin in the validator
// components, with userCnt users, and returns it with its Bitcoin chain. nodeArgs are
// added to the bitcoind command line.
func setupBitcoinSkyline(
	t *testing.T, ctx context.Context, confirmations, userCnt uint, nodeArgs ...string,
) (*cardanofw.ApexSystem, *cardanofw.TestBitcoinChain) {
	t.Helper()

	bitcoinConfig := cardanofw.NewBitcoinChainConfig(true)
	bitcoinConfig.ConfirmationBlockCount = confirmations
	bitcoinConfig.ExtraNodeArgs = nodeArgs

	apex := cardanofw.SetupAndRunSkylineBridge(
		t, ctx,
		cardanofw.WithAPIKey("test_api_key"),
		cardanofw.WithBitcoinConfig(bitcoinConfig),
		cardanofw.WithBitcoinInValidatorComponents(true),
		cardanofw.WithUserCnt(userCnt),
	)

	btc, err := apex.GetBitcoinChain()
	require.NoError(t, err)

	return apex, btc
}

// waitForBridgingAPI waits until the API of the validator components answers, which is some time
// after the setup returns. It never does when the validator components refuse their config, so a
// test that checks it first fails early and not on the timeout of its first transfer.
func waitForBridgingAPI(t *testing.T, ctx context.Context, apex *cardanofw.ApexSystem, apiKey string) {
	t.Helper()

	apiURL, err := apex.GetBridgingAPI()
	require.NoError(t, err)

	// no request has this txid, so a running API answers 404
	requestURL := fmt.Sprintf("%s/api/BridgingRequestState/Get?chainId=%s&txHash=%s",
		apiURL, cardanofw.ChainIDBitcoin, chainhash.Hash{1})

	require.Eventually(t, func() bool {
		_, err := cardanofw.GetBridgingRequestState(ctx, requestURL, apiKey)

		return err != nil && strings.Contains(err.Error(), fmt.Sprintf("code is %d", http.StatusNotFound))
	}, 3*time.Minute, time.Second, "the API does not answer, see validator-components.log")
}

// bitcoinBalanceSats returns the confirmed BTC of the address in satoshis.
func bitcoinBalanceSats(t *testing.T, ctx context.Context, btc *cardanofw.TestBitcoinChain, addr string) int64 {
	t.Helper()

	balance, err := btc.GetAddressBalance(ctx, addr)
	require.NoError(t, err)

	return cardanofw.WeiToSat(balance[cardanowallet.AdaTokenName]).Int64()
}

// bridgeBitcoinToPrimeRounded deposits amountSats from Bitcoin to the user on Prime and waits until
// the user holds exactly the amount rounded down to a whole 100 sat (one wBTC unit on Prime): the
// remainder goes to the bridging fee and is never credited. WaitForExactAmount fails when the
// balance passes the expected one, so a credited remainder fails the test.
func bridgeBitcoinToPrimeRounded(
	t *testing.T, ctx context.Context, apex *cardanofw.ApexSystem, user *cardanofw.TestApexUser, amountSats int64,
) {
	t.Helper()

	const satsPerPrimeUnit = int64(100)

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
		WeiAmount:        cardanofw.SatToWei(big.NewInt(amountSats)),
		SrcTokenID:       cardanofw.BTCTokenID,
		Receivers:        []*cardanofw.TestApexUser{user},
		TokensInfo:       tokensInfo,
	})
	require.NoError(t, err)

	credited := amountSats / satsPerPrimeUnit * satsPerPrimeUnit

	fmt.Printf("Deposit of %d sat sent, %d sat expected on Prime. hash: %s\n", amountSats, credited, txHash)

	// the wait ExecuteSingleBridging uses
	err = apex.WaitForExactAmount(ctx, user, cardanofw.ChainIDPrime,
		new(big.Int).Add(prev, cardanofw.SatToWei(big.NewInt(credited))), 100, 10*time.Second, tokensInfo.DstTokenName)
	require.NoError(t, err)
}

// Test_SkylineBitcoin_BatchTag checks that every transaction that spends a coin of the bridging or
// the fee address carries exactly one tag, SKYB ‖ batch id for a batch or SKYC ‖ batch id for a
// cancel, and that the ids are those of the batches confirmed on Blade: every batch id from 1 to
// the last confirmed one is on Bitcoin exactly once, and no other id is.
func Test_SkylineBitcoin_BatchTag(t *testing.T) {
	const payouts = 3

	ctx, cncl := context.WithCancel(context.Background())
	defer cncl()

	apex, btc := setupBitcoinSkyline(t, ctx, 2, 1)

	defer func() {
		require.True(t, apex.ApexBridgeProcessesRunning())
	}()

	user := apex.Users[0]
	sats := func(v int64) *big.Int { return cardanofw.SatToWei(big.NewInt(v)) }

	e2ehelper.ExecuteSingleBridging(
		t, ctx, apex, user, user, cardanofw.ChainIDBitcoin, cardanofw.ChainIDPrime, sats(3_000_000),
		cardanofw.BTCTokenID, true)

	// each payout waits for the previous one, so each goes in a batch of its own
	for i := range payouts {
		e2ehelper.ExecuteSingleBridging(
			t, ctx, apex, user, user, cardanofw.ChainIDPrime, cardanofw.ChainIDBitcoin, sats(int64(500_000+i*100_000)),
			cardanofw.WBTCTokenID, true)
	}

	lastID, err := apex.GetLastConfirmedBatchID(cardanofw.ChainIDBitcoin)
	require.NoError(t, err)
	require.GreaterOrEqual(t, lastID, uint64(payouts), "every payout has its own batch")

	spends, err := btc.BridgeSpends(ctx)
	require.NoError(t, err)

	seen := map[uint64]string{}

	for _, spend := range spends {
		fmt.Printf("bridge spend %s at %d: batch tags %v, cancel tags %v, data outputs %d\n",
			spend.TxID, spend.Height, spend.BatchTags, spend.CancelTags, spend.DataOutputs)

		require.Equal(t, 1, spend.DataOutputs, "%s must have exactly one OP_RETURN output, its tag", spend.TxID)
		require.Len(t, append(append([]uint64{}, spend.BatchTags...), spend.CancelTags...), 1,
			"%s must carry exactly one SKYB or SKYC tag", spend.TxID)

		for _, id := range append(append([]uint64{}, spend.BatchTags...), spend.CancelTags...) {
			require.NotContains(t, seen, id, "batch %d is on Bitcoin twice: %s and %s", id, seen[id], spend.TxID)

			seen[id] = spend.TxID
		}
	}

	for id := uint64(1); id <= lastID; id++ {
		require.Contains(t, seen, id, "batch %d confirmed on Blade has no tagged transaction on Bitcoin", id)
	}

	require.Len(t, seen, int(lastID), "a tagged transaction carries an id Blade never confirmed: %v", seen)
}

// Test_SkylineBitcoin_HotWalletIncrement sends a SKY fund deposit to the bridging address and
// checks that the oracle turns it into a hot wallet increment: the bitcoin token quantity of the
// bridge contract grows by exactly the deposit, as does the BTC at the bridging address. The
// framework funds the bridging address the same way at setup, which is checked first.
func Test_SkylineBitcoin_HotWalletIncrement(t *testing.T) {
	const fundSats = int64(50_000)

	ctx, cncl := context.WithCancel(context.Background())
	defer cncl()

	apex, btc := setupBitcoinSkyline(t, ctx, 2, 1)

	defer func() {
		require.True(t, apex.ApexBridgeProcessesRunning())
	}()

	quantity := func() *big.Int {
		q, err := apex.GetChainTokenQuantity(cardanofw.ChainIDBitcoin)
		require.NoError(t, err)

		return q
	}

	setupFund := btc.Config().FundAmount

	require.Eventually(t, func() bool {
		return quantity().Cmp(setupFund) == 0
	}, 3*time.Minute, 2*time.Second, "the setup increment of %s wei is not on Blade, quantity %s", setupFund, quantity())

	bridgeBefore := bitcoinBalanceSats(t, ctx, btc, btc.BridgingAddress())
	quantityBefore := quantity()

	txid, err := btc.FundHotWallet(ctx, apex.Users[0].BitcoinWallet.PrivateKeyHex(), cardanofw.SatToWei(big.NewInt(fundSats)))
	require.NoError(t, err)

	fmt.Printf("Fund deposit of %d sat sent. hash: %s\n", fundSats, txid)

	expected := new(big.Int).Add(quantityBefore, cardanofw.SatToWei(big.NewInt(fundSats)))

	require.Eventually(t, func() bool {
		return quantity().Cmp(expected) == 0
	}, 3*time.Minute, 2*time.Second, "quantity %s, expected %s", quantity(), expected)

	require.Equal(t, bridgeBefore+fundSats, bitcoinBalanceSats(t, ctx, btc, btc.BridgingAddress()))
}

// Test_SkylineBitcoin_LiquidityInvariant bridges BTC both ways and checks after every transfer
// that the bitcoin token quantity of the bridge contract equals the BTC at the bridging address
// (the fee address excluded). At the end it checks the fee address: it gained exactly the fee
// address bridging amount of every payout request, less the network fees and anchors of the
// batches.
func Test_SkylineBitcoin_LiquidityInvariant(t *testing.T) {
	if cardanofw.ShouldSkipE2RRedundantTests() {
		t.Skip()
	}

	ctx, cncl := context.WithCancel(context.Background())
	defer cncl()

	apex, btc := setupBitcoinSkyline(t, ctx, 2, 1)

	defer func() {
		require.True(t, apex.ApexBridgeProcessesRunning())
	}()

	user := apex.Users[0]
	sats := func(v int64) *big.Int { return cardanofw.SatToWei(big.NewInt(v)) }

	requireInvariant := func(step string) {
		t.Helper()

		var quantity, held *big.Int

		require.Eventually(t, func() bool {
			q, err := apex.GetChainTokenQuantity(cardanofw.ChainIDBitcoin)
			if err != nil {
				return false
			}

			quantity, held = q, sats(bitcoinBalanceSats(t, ctx, btc, btc.BridgingAddress()))

			return quantity.Cmp(held) == 0
		}, 3*time.Minute, 2*time.Second, "%s: contract quantity %s wei, bridging address %s wei", step, quantity, held)

		fmt.Printf("%s: contract quantity == bridging address == %s sat\n", step, cardanofw.WeiToSat(quantity))
	}

	requireInvariant("after setup")

	feeBefore := bitcoinBalanceSats(t, ctx, btc, btc.FeeAddress())

	deposits := []int64{100_000, 250_050, 1_000_000} // 250_050 leaves a remainder below 100 sat on Prime
	for _, amount := range deposits {
		bridgeBitcoinToPrimeRounded(t, ctx, apex, user, amount)

		requireInvariant(fmt.Sprintf("after the deposit of %d sat", amount))
	}

	payouts := []int64{100_000, 200_000, 300_000}
	for _, amount := range payouts {
		e2ehelper.ExecuteSingleBridging(
			t, ctx, apex, user, user, cardanofw.ChainIDPrime, cardanofw.ChainIDBitcoin, sats(amount),
			cardanofw.WBTCTokenID, true)

		requireInvariant(fmt.Sprintf("after the payout of %d sat", amount))
	}

	spends, err := btc.BridgeSpends(ctx)
	require.NoError(t, err)

	var costSats int64

	for _, spend := range spends {
		costSats += spend.NetworkFeeSats() + spend.AnchorSats
	}

	feeAddrBridging := cardanofw.WeiToSat(btc.Config().FeeAddrBridging).Int64()
	expectedFee := feeBefore + int64(len(payouts))*feeAddrBridging - costSats

	require.Equal(t, expectedFee, bitcoinBalanceSats(t, ctx, btc, btc.FeeAddress()),
		"fee address: %d before, %d payouts of %d sat, %d sat of network fees and anchors over %d batches",
		feeBefore, len(payouts), feeAddrBridging, costSats, len(spends))
}

// Test_SkylineBitcoin_ForceFullBatch sends three times more Prime -> Bitcoin requests at once than
// fit in one batch and checks that the bridge splits them into sequential batches, none over the
// limit, that pay every receiver exactly once.
//
// Blade closes a batch when it is full or, with fewer requests, on a timeout, so the first batch may
// be partial. Bitcoin mines no block until Blade has confirmed every request: the first batch cannot
// settle before that, the other requests wait for it, and at least two batches must be full.
func Test_SkylineBitcoin_ForceFullBatch(t *testing.T) {
	if cardanofw.ShouldSkipE2RRedundantTests() {
		t.Skip()
	}

	const (
		senders           = 5 // they send in parallel, so that they do not share UTXOs on Prime
		requestsPerSender = 3
		requests          = senders * requestsPerSender
		maxPerBatch       = cardanofw.BitcoinMaxTxsPerBatch
		depositSats       = int64(1_000_000)
		numRetries        = 150
		waitTime          = 10 * time.Second
	)

	require.Equal(t, 3*maxPerBatch, requests)

	ctx, cncl := context.WithCancel(context.Background())
	defer cncl()

	apex, btc := setupBitcoinSkyline(t, ctx, 2, senders)

	defer func() {
		require.True(t, apex.ApexBridgeProcessesRunning())
	}()

	sats := func(v int64) *big.Int { return cardanofw.SatToWei(big.NewInt(v)) }

	toPrime, err := apex.GetBridgingTokensInfo(cardanofw.ChainIDBitcoin, cardanofw.ChainIDPrime, cardanofw.BTCTokenID)
	require.NoError(t, err)

	toBitcoin, err := apex.GetBridgingTokensInfo(cardanofw.ChainIDPrime, cardanofw.ChainIDBitcoin, cardanofw.WBTCTokenID)
	require.NoError(t, err)

	// every sender gets its wBTC on Prime
	deposits, depositsCtx := errgroup.WithContext(ctx)

	for _, user := range apex.Users[:senders] {
		deposits.Go(func() error {
			if _, err := apex.SubmitBridgingRequest(cardanofw.SubmitBridgingRequestData{
				Context:          depositsCtx,
				SourceChain:      cardanofw.ChainIDBitcoin,
				DestinationChain: cardanofw.ChainIDPrime,
				Sender:           user,
				WeiAmount:        sats(depositSats),
				SrcTokenID:       cardanofw.BTCTokenID,
				Receivers:        []*cardanofw.TestApexUser{user},
				TokensInfo:       toPrime,
			}); err != nil {
				return err
			}

			return apex.WaitForExactAmount(depositsCtx, user, cardanofw.ChainIDPrime, sats(depositSats),
				numRetries, waitTime, toPrime.DstTokenName)
		})
	}

	require.NoError(t, deposits.Wait())

	// every request has a receiver and an amount of its own, so that a payout tells which one it is
	receivers := make([]*cardanofw.TestApexUser, requests)
	amounts := make([]int64, requests)
	txHashes := make([]string, requests)

	for i := range receivers {
		addr, err := btcfw.NewReceiveAddress(btcfw.ScriptClassP2WPKH, btc.Config().Network)
		require.NoError(t, err)

		receivers[i] = &cardanofw.TestApexUser{HasBitcoinWallet: true, BitcoinAddress: addr}
		amounts[i] = 100_000 + int64(i)*100
	}

	nonceBefore, err := apex.GetLastConfirmedTxNonce(cardanofw.ChainIDBitcoin)
	require.NoError(t, err)

	btc.Node().StopMiner()

	submits, submitsCtx := errgroup.WithContext(ctx)

	for s, user := range apex.Users[:senders] {
		submits.Go(func() error {
			for i := s * requestsPerSender; i < (s+1)*requestsPerSender; i++ {
				txHash, err := apex.SubmitBridgingRequest(cardanofw.SubmitBridgingRequestData{
					Context:          submitsCtx,
					SourceChain:      cardanofw.ChainIDPrime,
					DestinationChain: cardanofw.ChainIDBitcoin,
					Sender:           user,
					WeiAmount:        sats(amounts[i]),
					SrcTokenID:       cardanofw.WBTCTokenID,
					Receivers:        []*cardanofw.TestApexUser{receivers[i]},
					TokensInfo:       toBitcoin,
				})
				if err != nil {
					return fmt.Errorf("request %d: %w", i, err)
				}

				txHashes[i] = txHash

				fmt.Printf("%s request %d of %d sat sent. hash: %s\n", time.Now().UTC().Format(time.TimeOnly), i, amounts[i], txHash)
			}

			return nil
		})
	}

	require.NoError(t, submits.Wait())

	var nonce uint64

	if !assert.Eventually(t, func() bool {
		var err error

		nonce, err = apex.GetLastConfirmedTxNonce(cardanofw.ChainIDBitcoin)

		return err == nil && nonce == nonceBefore+requests
	}, 10*time.Minute, 2*time.Second) {
		printPrimeRequests(t, ctx, apex, txHashes)
		require.FailNow(t, "Blade has not confirmed every request", "%d of %d confirmed", nonce-nonceBefore, requests)
	}

	settled, err := btc.BridgeSpends(ctx)
	require.NoError(t, err)
	require.Empty(t, settled, "no batch may settle while Bitcoin mines no block")

	fmt.Printf("%s Blade confirmed all %d requests, mining again\n", time.Now().UTC().Format(time.TimeOnly), requests)

	btc.Node().StartMiner(btcfw.DefaultMineInterval)

	for i, receiver := range receivers {
		require.NoError(t, apex.WaitForExactAmount(ctx, receiver, cardanofw.ChainIDBitcoin, sats(amounts[i]),
			numRetries, waitTime, toBitcoin.DstTokenName), "request %d", i)
	}

	spends, err := btc.BridgeSpends(ctx)
	require.NoError(t, err)

	var (
		paid        []int64
		fullBatches int
		lastID      uint64
	)

	for _, spend := range spends {
		fmt.Printf("bridge spend %s at %d: batch tags %v, payouts %v\n",
			spend.TxID, spend.Height, spend.BatchTags, spend.PayoutSats)

		require.Empty(t, spend.CancelTags, "%s cancels a batch", spend.TxID)
		require.Len(t, spend.BatchTags, 1, "%s must carry one SKYB tag", spend.TxID)
		require.Equal(t, lastID+1, spend.BatchTags[0], "%s: the batches must be sequential", spend.TxID)
		require.LessOrEqual(t, len(spend.PayoutSats), maxPerBatch, "%s pays more requests than a batch may have", spend.TxID)

		lastID = spend.BatchTags[0]
		paid = append(paid, spend.PayoutSats...)

		if len(spend.PayoutSats) == maxPerBatch {
			fullBatches++
		}
	}

	require.ElementsMatch(t, amounts, paid, "every request must be paid exactly once")
	require.GreaterOrEqual(t, fullBatches, 2, "the waiting requests must fill the batches")
}

// printPrimeRequests prints for each request from Prime what the bridge knows of it and whether its
// transaction is still on Prime. It tells a request the bridge has missed from one that a fork of the
// local Prime chain has dropped after it was sent. A service that does not answer must not hang the
// failed test, so each lookup has a time limit.
func printPrimeRequests(t *testing.T, ctx context.Context, apex *cardanofw.ApexSystem, txHashes []string) {
	t.Helper()

	const lookupTimeout = 10 * time.Second

	apiURL, err := apex.GetBridgingAPI()
	require.NoError(t, err)

	provider := cardanowallet.NewTxProviderOgmios(apex.PrimeInfo.OgmiosURL)
	defer provider.Dispose()

	bridgeStatus := func(txHash string) string {
		lookupCtx, cancel := context.WithTimeout(ctx, lookupTimeout)
		defer cancel()

		state, err := cardanofw.GetBridgingRequestState(lookupCtx,
			fmt.Sprintf("%s/api/BridgingRequestState/Get?chainId=%s&txHash=%s",
				apiURL, cardanofw.ChainIDPrime, txHash), "test_api_key")
		if err != nil {
			return err.Error()
		}

		return state.Status
	}

	isOnPrime := func(txHash string) (onPrime bool, err error) {
		lookupCtx, cancel := context.WithTimeout(ctx, lookupTimeout)
		defer cancel()

		for _, addr := range apex.PrimeInfo.MultisigAddr {
			if onPrime, err = cardanowallet.IsTxInUtxos(lookupCtx, provider, addr, txHash); onPrime {
				return true, nil
			}
		}

		return false, err
	}

	for i, txHash := range txHashes {
		onPrime, err := isOnPrime(txHash)

		fmt.Printf("request %d %s: bridge state %q, on Prime %t (err %v)\n", i, txHash, bridgeStatus(txHash), onPrime, err)
	}
}

// Test_SkylineBitcoin_AllDirections bridges BTC to wBTC on every kind of chain Bitcoin is connected
// to (Prime, Vector, Cardano, Nexus as the EVM chain, and Solana) and the wBTC back to BTC. The
// round trips run at the same time, each with a user of its own, and every transfer waits for the
// receiver's balance to grow by exactly the bridged amount.
func Test_SkylineBitcoin_AllDirections(t *testing.T) {
	if cardanofw.ShouldSkipE2RRedundantTests() {
		t.Skip()
	}

	// a whole number of wBTC units on every chain (100 sat with the 6 decimals of a Cardano chain)
	const amountSats = int64(1_000_000)

	chains := []cardanofw.ChainID{
		cardanofw.ChainIDPrime,
		cardanofw.ChainIDVector,
		cardanofw.ChainIDCardano,
		cardanofw.ChainIDNexus,
		cardanofw.ChainIDSolana,
	}

	ctx, cncl := context.WithCancel(context.Background())
	defer cncl()

	bitcoinConfig := cardanofw.NewBitcoinChainConfig(true)
	bitcoinConfig.ConfirmationBlockCount = 2

	// the local Solana faucet holds 1,000,000 SOL, and the default amount for this many users needs more
	solanaConfig := cardanofw.NewSolanaChainConfig(true)
	solanaConfig.FundAmount = cardanofw.SolanaToWei(big.NewInt(10_000))

	apex := cardanofw.SetupAndRunSkylineBridge(
		t, ctx,
		cardanofw.WithAPIKey("test_api_key"),
		cardanofw.WithPrimeConfig(cardanofw.NewPrimeChainConfig()),
		// the tokens the Solana directions put on Vector: without a name for each of them the
		// validator components refuse the directions config
		cardanofw.WithVectorConfig(cardanofw.NewVectorChainConfig(map[uint16]string{
			cardanofw.ASOLTokenID:  cardanofw.ASOLTokenName,
			cardanofw.USDTTokenID:  cardanofw.USDTTokenName,
			cardanofw.SAP3XTokenID: cardanofw.SAP3XTokenName,
		})),
		cardanofw.WithCardanoConfig(cardanofw.NewCardanoChainConfig(true)),
		cardanofw.WithNexusConfig(cardanofw.NewNexusChainConfig(true)),
		cardanofw.WithSolanaConfig(solanaConfig),
		cardanofw.WithBitcoinConfig(bitcoinConfig),
		cardanofw.WithBitcoinInValidatorComponents(true),
		cardanofw.WithUserCnt(uint(len(chains))),
	)

	defer func() {
		require.True(t, apex.ApexBridgeProcessesRunning())
	}()

	amount := cardanofw.SatToWei(big.NewInt(amountSats))

	waitForBridgingAPI(t, ctx, apex, "test_api_key")

	// the group returns only when all of its parallel round trips are done
	t.Run("round trips", func(t *testing.T) {
		for i, chain := range chains {
			user := apex.Users[i]

			t.Run(chain, func(t *testing.T) {
				t.Parallel()

				e2ehelper.ExecuteSingleBridging(
					t, ctx, apex, user, user, cardanofw.ChainIDBitcoin, chain, amount, cardanofw.BTCTokenID, true)

				fmt.Printf("Bitcoin -> %s done\n", chain)

				e2ehelper.ExecuteSingleBridging(
					t, ctx, apex, user, user, chain, cardanofw.ChainIDBitcoin, amount, cardanofw.WBTCTokenID, true)

				fmt.Printf("%s -> Bitcoin done\n", chain)
			})
		}
	})
}

// Test_SkylineBitcoin_Consolidation makes a payout that needs more coins of the bridging address
// than one batch can spend, and checks that the bridge first merges coins in a consolidation batch
// that pays nobody and then makes the payout exactly once.
//
// No input limit is configured: the cap is the one the size limit of a batch transaction gives for
// the real bridging script. The bridging address holds nothing but the small deposits.
func Test_SkylineBitcoin_Consolidation(t *testing.T) {
	if cardanofw.ShouldSkipE2RRedundantTests() {
		t.Skip()
	}

	const (
		depositSats  = int64(50_000)
		extraCoins   = 8
		maxPrimeTxs  = 100 // so that the deposits do not wait for a Prime batch per 5 of them
		numRetries   = 150
		waitTime     = 10 * time.Second
		booksTimeout = 3 * time.Minute
	)

	ctx, cncl := context.WithCancel(context.Background())
	defer cncl()

	bitcoinConfig := cardanofw.NewBitcoinChainConfig(true)
	bitcoinConfig.ConfirmationBlockCount = 2
	bitcoinConfig.FundAmount = nil // one large coin would pay everything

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

	btc, err := apex.GetBitcoinChain()
	require.NoError(t, err)

	require.NoError(t, apex.UpdateChainMaxNumberOfTransactions(cardanofw.ChainIDPrime, maxPrimeTxs))

	user := apex.Users[0]
	sats := func(v int64) *big.Int { return cardanofw.SatToWei(big.NewInt(v)) }

	// with a single output the cap is at its highest, so more coins than this never fit
	inputCap := txbuilder.MaxInputsPerBatch(1, btc.BridgeScripts().Bridge)
	deposits := int64(inputCap + extraCoins)
	coinSats := depositSats + cardanofw.WeiToSat(bitcoinConfig.MinBridgingFee).Int64() +
		cardanofw.WeiToSat(bitcoinConfig.MinOperationFee).Int64()
	payoutSats := deposits * depositSats

	// what the batch takes from the bridging address: the payout and the fee address amount
	takenSats := payoutSats + cardanofw.WeiToSat(bitcoinConfig.FeeAddrBridging).Int64()
	coinsNeeded := (takenSats + coinSats - 1) / coinSats

	require.Greater(t, coinsNeeded, int64(inputCap), "the payout must need more coins than a batch can spend")
	require.LessOrEqual(t, takenSats, deposits*coinSats, "the deposits must cover the payout")

	fmt.Printf("input cap %d, %d deposits of %d sat, payout %d sat needs %d coins\n",
		inputCap, deposits, depositSats, payoutSats, coinsNeeded)

	toPrime, err := apex.GetBridgingTokensInfo(cardanofw.ChainIDBitcoin, cardanofw.ChainIDPrime, cardanofw.BTCTokenID)
	require.NoError(t, err)

	// each deposit spends the confirmed change of the previous one, so each gets a block
	btc.Node().StopMiner()

	for i := range deposits {
		_, err := apex.SubmitBridgingRequest(cardanofw.SubmitBridgingRequestData{
			Context:          ctx,
			SourceChain:      cardanofw.ChainIDBitcoin,
			DestinationChain: cardanofw.ChainIDPrime,
			Sender:           user,
			WeiAmount:        sats(depositSats),
			SrcTokenID:       cardanofw.BTCTokenID,
			Receivers:        []*cardanofw.TestApexUser{user},
			TokensInfo:       toPrime,
		})
		require.NoError(t, err, "deposit %d", i)

		_, err = btc.Node().Mine(ctx, 1)
		require.NoError(t, err)
	}

	btc.Node().StartMiner(btcfw.DefaultMineInterval)

	coins, err := btc.Node().Provider().GetUtxos(ctx, btc.BridgingAddress())
	require.NoError(t, err)
	require.Len(t, coins, int(deposits), "every deposit is one coin of the bridging address")

	require.NoError(t, apex.WaitForExactAmount(ctx, user, cardanofw.ChainIDPrime, sats(payoutSats),
		numRetries, waitTime, toPrime.DstTokenName))

	addr, err := btcfw.NewReceiveAddress(btcfw.ScriptClassP2WPKH, bitcoinConfig.Network)
	require.NoError(t, err)

	receiver := &cardanofw.TestApexUser{HasBitcoinWallet: true, BitcoinAddress: addr}

	e2ehelper.ExecuteSingleBridging(
		t, ctx, apex, user, receiver, cardanofw.ChainIDPrime, cardanofw.ChainIDBitcoin, sats(payoutSats),
		cardanofw.WBTCTokenID, true)

	spends, err := btc.BridgeSpends(ctx)
	require.NoError(t, err)

	for _, spend := range spends {
		fmt.Printf("bridge spend %s at %d: batch tags %v, cancel tags %v, %d bridging inputs, payouts %v\n",
			spend.TxID, spend.Height, spend.BatchTags, spend.CancelTags, spend.BridgeInputs, spend.PayoutSats)
	}

	require.Len(t, spends, 2, "one consolidation and one payout")

	consolidation, payout := spends[0], spends[1]

	require.Equal(t, []uint64{1}, consolidation.BatchTags)
	require.Empty(t, consolidation.CancelTags)
	require.Empty(t, consolidation.PayoutSats, "a consolidation pays no receiver")
	require.Greater(t, consolidation.BridgeInputs, 1)
	require.LessOrEqual(t, consolidation.BridgeInputs, inputCap)
	require.Equal(t, consolidation.BridgeInSats, consolidation.BridgeOutSats,
		"a consolidation takes nothing from the bridging address")

	require.Equal(t, []uint64{2}, payout.BatchTags)
	require.Empty(t, payout.CancelTags)
	require.Equal(t, []int64{payoutSats}, payout.PayoutSats, "the request is paid exactly once")
	require.LessOrEqual(t, payout.BridgeInputs, int(deposits)-consolidation.BridgeInputs+1,
		"the payout spends the merged coin and what was not merged")

	// the books match the BTC held
	held := sats(bitcoinBalanceSats(t, ctx, btc, btc.BridgingAddress()))
	require.Equal(t, sats(deposits*coinSats-takenSats), held)

	require.Eventually(t, func() bool {
		quantity, err := apex.GetChainTokenQuantity(cardanofw.ChainIDBitcoin)

		return err == nil && quantity.Cmp(held) == 0
	}, booksTimeout, 2*time.Second, "the contract quantity must equal the %s wei held", held)
}

// Test_SkylineBitcoin_DepositRBF replaces an unconfirmed deposit that does not signal BIP125
// replaceability with another one that pays a higher fee (full RBF), and checks that:
//   - the request is tracked and executed under the txid of the replacement;
//   - only the amount of the replacement is credited;
//   - the API has no request under the replaced txid, never reports either deposit as failed, and
//     gives the txid of the replacement once that is confirmed.
//
// A second user spends the coin of its deposit elsewhere: the API reports that deposit as failed once
// the other payment is confirmed, not before, and nothing is credited (AD-1310).
func Test_SkylineBitcoin_DepositRBF(t *testing.T) {
	const (
		apiKey          = "test_api_key"
		replacedSats    = int64(1_000_000)
		replacementSats = int64(1_500_000) // another amount tells which deposit was credited
		replacementRate = 20               // sat/vB, ten times the rate of the first deposit
	)

	ctx, cncl := context.WithCancel(context.Background())
	defer cncl()

	apex, btc := setupBitcoinSkyline(t, ctx, 2, 2)

	defer func() {
		require.True(t, apex.ApexBridgeProcessesRunning())
	}()

	user, loser, node := apex.Users[0], apex.Users[1], btc.Node()

	apiURL, err := apex.GetBridgingAPI()
	require.NoError(t, err)

	toPrime, err := apex.GetBridgingTokensInfo(cardanofw.ChainIDBitcoin, cardanofw.ChainIDPrime, cardanofw.BTCTokenID)
	require.NoError(t, err)

	before, err := apex.GetBalanceWithTokenName(ctx, loser, cardanofw.ChainIDPrime, toPrime.DstTokenName)
	require.NoError(t, err)

	loserBefore := before[toPrime.DstTokenName]

	deposit := func(user *cardanofw.TestApexUser, amountSats int64, opts cardanofw.BitcoinDepositOptions) chainhash.Hash {
		t.Helper()

		txidStr, err := btc.SendDeposit(cardanofw.BridgingRequestParams{
			Ctx:         ctx,
			DestChainID: cardanofw.ChainIDPrime,
			PrivateKey:  user.BitcoinWallet.PrivateKeyHex(),
			Receivers: map[string]cardanofw.ReceiverAmount{
				user.GetAddress(cardanofw.ChainIDPrime): {
					TokenID: cardanofw.BTCTokenID, Amount: cardanofw.SatToWei(big.NewInt(amountSats)),
				},
			},
			FeeAmount:    btc.Config().MinBridgingFee,
			OperationFee: btc.Config().MinOperationFee,
		}, opts)
		require.NoError(t, err)

		txid, err := chainhash.NewHashFromStr(txidStr)
		require.NoError(t, err)

		return *txid
	}

	requireState := func(txid chainhash.Hash, state btcprovider.TxState) {
		t.Helper()

		status, err := node.Provider().GetTxStatus(ctx, txid)
		require.NoError(t, err)
		require.Equal(t, state, status.State, "state of %s", txid)
	}

	hasFailed := func(txid chainhash.Hash) (*cardanofw.HasTxFailedResponse, error) {
		return cardanofw.GetHasTxFailed(ctx, fmt.Sprintf("%s/api/OracleState/GetHasTxFailed?chainId=%s&txHash=%s&ttl=0",
			apiURL, cardanofw.ChainIDBitcoin, txid), apiKey)
	}

	notFound := fmt.Sprintf("code is %d", http.StatusNotFound)

	requestState := func(txid chainhash.Hash) error {
		_, err := cardanofw.GetBridgingRequestState(ctx, fmt.Sprintf(
			"%s/api/BridgingRequestState/Get?chainId=%s&txHash=%s", apiURL, cardanofw.ChainIDBitcoin, txid), apiKey)

		return err
	}

	// the bridge has no request under the txid, and the API answers so about the deposit
	requireAnswer := func(txid chainhash.Hash, expected cardanofw.HasTxFailedResponse) {
		t.Helper()

		require.ErrorContains(t, requestState(txid), notFound)

		resp, err := hasFailed(txid)
		require.NoError(t, err)
		require.Equal(t, expected, *resp, "deposit %s", txid)
	}

	waitForBridgingAPI(t, ctx, apex, apiKey)

	// no block may confirm the first deposit before it is replaced
	node.StopMiner()

	replaced := deposit(user, replacedSats, cardanofw.BitcoinDepositOptions{NoRBFSignal: true})
	requireState(replaced, btcprovider.TxStateMempool)

	replacedTx, err := node.Provider().GetTx(ctx, replaced)
	require.NoError(t, err)

	for _, in := range replacedTx.TxIn {
		require.Equal(t, wire.MaxTxInSequenceNum, in.Sequence, "the first deposit must not signal replaceability")
	}

	lost := deposit(loser, replacedSats, cardanofw.BitcoinDepositOptions{})
	requireState(lost, btcprovider.TxStateMempool)

	// the API follows a deposit from the first question about it, once the indexer has a confirmed block
	for _, txid := range []chainhash.Hash{replaced, lost} {
		require.Eventually(t, func() bool {
			_, err := hasFailed(txid)

			return err == nil
		}, time.Minute, time.Second, "the API does not follow deposit %s", txid)
	}

	requireAnswer(replaced, cardanofw.HasTxFailedResponse{})
	requireAnswer(lost, cardanofw.HasTxFailedResponse{})

	replacement := deposit(user, replacementSats, cardanofw.BitcoinDepositOptions{FeeRate: replacementRate})
	require.NotEqual(t, replaced, replacement)

	replacementTx, err := node.Provider().GetTx(ctx, replacement)
	require.NoError(t, err)
	require.Equal(t, replacedTx.TxIn[0].PreviousOutPoint, replacementTx.TxIn[0].PreviousOutPoint,
		"both deposits must spend the same coin")

	requireState(replacement, btcprovider.TxStateMempool)
	requireState(replaced, btcprovider.TxStateNotFound)

	fmt.Printf("Deposit %s replaced by %s\n", replaced, replacement)

	payment, err := btc.SendRawPayment(ctx, loser.BitcoinWallet.PrivateKeyHex(), []btcsendtx.SendReceiver{
		{Addr: user.GetAddress(cardanofw.ChainIDBitcoin), Amount: uint64(replacedSats)},
	})
	require.NoError(t, err)
	requireState(payment.TxHash(), btcprovider.TxStateMempool)
	requireState(lost, btcprovider.TxStateNotFound)

	fmt.Printf("The coin of deposit %s is spent by %s\n", lost, payment.TxHash())

	requireAnswer(replaced, cardanofw.HasTxFailedResponse{})
	requireAnswer(lost, cardanofw.HasTxFailedResponse{})

	// one block with both conflicts is not enough for an answer; the API looks for new blocks every 5s
	_, err = node.Mine(ctx, 1)
	require.NoError(t, err)

	for _, txid := range []string{replacement.String(), payment.TxHash().String()} {
		depth, err := node.TxConfirmations(ctx, txid)
		require.NoError(t, err)
		require.EqualValues(t, 1, depth)
	}

	for range 15 {
		requireAnswer(replaced, cardanofw.HasTxFailedResponse{})
		requireAnswer(lost, cardanofw.HasTxFailedResponse{})
		time.Sleep(time.Second)
	}

	node.StartMiner(btcfw.DefaultMineInterval)

	state, err := cardanofw.WaitForRequestStates(ctx, apex, cardanofw.ChainIDBitcoin, replacement.String(), apiKey,
		[]string{cardanofw.BatchStateExecuted}, 600)
	require.NoError(t, err)
	require.Equal(t, cardanofw.BatchStateExecuted, state)

	require.NoError(t, apex.WaitForExactAmount(ctx, user, cardanofw.ChainIDPrime,
		cardanofw.SatToWei(big.NewInt(replacementSats)), 30, 10*time.Second, toPrime.DstTokenName))

	resp, err := hasFailed(replacement)
	require.NoError(t, err)
	require.False(t, resp.Failed)

	requireState(replaced, btcprovider.TxStateNotFound)

	// the API looks through the confirmed blocks on its own, a little after the bridge
	require.Eventually(t, func() bool {
		resp, err := hasFailed(lost)

		return err == nil && resp.Failed
	}, 2*time.Minute, time.Second, "deposit %s is not reported as failed", lost)

	requireAnswer(replaced, cardanofw.HasTxFailedResponse{ReplacedBy: replacement.String()})
	requireAnswer(lost, cardanofw.HasTxFailedResponse{Failed: true})

	balance, err := apex.GetBalanceWithTokenName(ctx, loser, cardanofw.ChainIDPrime, toPrime.DstTokenName)
	require.NoError(t, err)
	require.Equal(t, loserBefore, balance[toPrime.DstTokenName], "the failed deposit was credited")
}
