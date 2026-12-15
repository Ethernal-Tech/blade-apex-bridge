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

// TestDeriveBridgeScriptsGolden pins the derivation to fixed keys and addresses. The vector MUST
// match apex-bridge's bitcoin.DeriveBridgeScripts (branch AD-1273/bitcoin-batcher): the expected
// values were computed with it from the same keys. The matching apex-bridge test is
// TestDeriveBridgeScriptsGolden in apex-bridge bitcoin/bridge_scripts_test.go; both must use the
// same keys and expected addresses. If the two derivations drift apart, the
// framework would fund and deposit to addresses the validators do not control.
//
// The payment keys are the x-only public keys of the private keys 1..4 and the fee keys those of
// 101..104.
func TestDeriveBridgeScriptsGolden(t *testing.T) {
	t.Parallel()

	paymentKeys := []string{
		"79be667ef9dcbbac55a06295ce870b07029bfcdb2dce28d959f2815b16f81798",
		"c6047f9441ed7d6d3045406e95c07cd85c778e4b8cef3ca7abac09b95c709ee5",
		"f9308a019258c31049344f85f89d5229b531c845836f99b08601f113bce036f9",
		"e493dbf1c10d80f3581e4904930b1404cc6c13900ee0758474fa94abe8c4cd13",
	}
	feeKeys := []string{
		"311091dd9860e8e20ee13473c1155f5f69635e394704eaa74009452246cfa9b3",
		"3049f7ffc71d744bd9bed6f42dc6a28974e3a1b9d30671f800e5d46389103c7e",
		"34c1fd04d301be89b31c0442d3e6ac24883928b45a9340781867d4232ec2dbdf",
		"1880c9ad32fbb07e1fb52a688d9d6fe6db0df90ecd4c9483203f636ee00926dc",
	}

	const (
		wantBridge = "bcrt1p3hpfcudfen6ysnrzm7vhjyjulauvgmnfk94xnd9r4s2patknrszq35j3aw"
		wantFee    = "bcrt1pvf2j36eet535dde6k5t4at5vx8fel5sw6nw9cpkg6975quujtxfqv2t6v9"
		wantK      = 3
	)

	keys := make([]ValidatorKeys, len(paymentKeys))

	for i := range keys {
		payment, err := wallet.ParseXOnlyPubKeyHex(paymentKeys[i])
		require.NoError(t, err)

		fee, err := wallet.ParseXOnlyPubKeyHex(feeKeys[i])
		require.NoError(t, err)

		keys[i] = ValidatorKeys{Payment: payment, Fee: fee}
	}

	scripts, err := DeriveBridgeScripts(keys)
	require.NoError(t, err)

	bridge, fee, err := scripts.Addresses(common.NetworkRegtest)
	require.NoError(t, err)
	require.Equal(t, wantBridge, bridge)
	require.Equal(t, wantFee, fee)
	require.EqualValues(t, wantK, scripts.Bridge.K())
	require.EqualValues(t, wantK, scripts.Fee.K())
}
