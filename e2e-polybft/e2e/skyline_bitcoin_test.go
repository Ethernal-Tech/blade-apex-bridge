package e2e

import (
	"bytes"
	"context"
	"math/big"
	"strings"
	"testing"
	"time"

	"github.com/0xPolygon/polygon-edge/e2e-polybft/btcfw"
	"github.com/0xPolygon/polygon-edge/e2e-polybft/cardanofw"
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
