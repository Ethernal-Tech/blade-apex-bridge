package btcfw

import (
	"math/big"
	"strings"
	"testing"

	"github.com/Ethernal-Tech/bitcoin-infrastructure/common"
	"github.com/Ethernal-Tech/bitcoin-infrastructure/wallet"
	"github.com/stretchr/testify/require"
)

func newValidatorKeys(t *testing.T, n int) []ValidatorKeys {
	t.Helper()

	keys := make([]ValidatorKeys, n)

	for i := range keys {
		payment, err := wallet.GenerateKey()
		require.NoError(t, err)

		fee, err := wallet.GenerateKey()
		require.NoError(t, err)

		keys[i] = ValidatorKeys{Payment: payment.PublicKey(), Fee: fee.PublicKey()}
	}

	return keys
}

func TestDeriveBridgeScripts(t *testing.T) {
	t.Parallel()

	keys := newValidatorKeys(t, 4)

	scripts, err := DeriveBridgeScripts(keys)
	require.NoError(t, err)

	bridge, fee, err := scripts.Addresses(common.NetworkRegtest)
	require.NoError(t, err)
	require.NotEqual(t, bridge, fee)

	for _, addr := range []string{bridge, fee} {
		require.True(t, strings.HasPrefix(addr, "bcrt1p"), addr)

		script, err := wallet.PkScriptFromAddress(addr, common.NetworkRegtest)
		require.NoError(t, err)
		require.Len(t, script, 34)
	}

	require.Equal(t, wallet.Threshold(4), scripts.Bridge.K())

	// the order of the validators does not change the addresses
	reversed := []ValidatorKeys{keys[3], keys[2], keys[1], keys[0]}

	again, err := DeriveBridgeScripts(reversed)
	require.NoError(t, err)

	bridge2, fee2, err := again.Addresses(common.NetworkRegtest)
	require.NoError(t, err)
	require.Equal(t, bridge, bridge2)
	require.Equal(t, fee, fee2)
}

func TestDeriveBridgeScriptsErrors(t *testing.T) {
	t.Parallel()

	_, err := DeriveBridgeScripts(nil)
	require.Error(t, err)

	keys := newValidatorKeys(t, 3)
	keys[1].Fee = keys[0].Payment // a payment key reused as a fee key

	_, err = DeriveBridgeScripts(keys)
	require.Error(t, err)
}

func TestValidatorKeysFromChainData(t *testing.T) {
	t.Parallel()

	keys := newValidatorKeys(t, 1)

	slots := [4]*big.Int{
		new(big.Int).SetBytes(keys[0].Payment.Bytes()),
		new(big.Int).SetBytes(keys[0].Fee.Bytes()),
		big.NewInt(0),
		big.NewInt(0),
	}

	got, err := ValidatorKeysFromChainData(slots)
	require.NoError(t, err)
	require.Equal(t, keys[0], got)

	slots[3] = big.NewInt(1)

	_, err = ValidatorKeysFromChainData(slots)
	require.Error(t, err)

	slots[3] = big.NewInt(0)
	slots[0] = big.NewInt(0)

	_, err = ValidatorKeysFromChainData(slots)
	require.Error(t, err)
}

func TestWallet(t *testing.T) {
	t.Parallel()

	w, err := NewWallet(common.NetworkRegtest)
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(w.Address(), "bcrt1p"))

	script, err := wallet.PkScriptFromAddress(w.Address(), common.NetworkRegtest)
	require.NoError(t, err)
	require.Equal(t, script, w.PkScript())

	same, err := NewWalletFromHex(w.PrivateKeyHex(), common.NetworkRegtest)
	require.NoError(t, err)
	require.Equal(t, w.Address(), same.Address())

	_, err = NewWalletFromHex("zz", common.NetworkRegtest)
	require.Error(t, err)
	_, err = NewWalletFromHex("00", common.NetworkRegtest)
	require.Error(t, err)
}
