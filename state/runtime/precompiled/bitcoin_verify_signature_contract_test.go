package precompiled_test

import (
	"crypto/sha256"
	"math/big"
	"os"
	"strings"
	"testing"

	"github.com/0xPolygon/polygon-edge/chain"
	"github.com/0xPolygon/polygon-edge/contracts"
	"github.com/0xPolygon/polygon-edge/helper/hex"
	"github.com/0xPolygon/polygon-edge/state"
	itrie "github.com/0xPolygon/polygon-edge/state/immutable-trie"
	"github.com/0xPolygon/polygon-edge/state/runtime/precompiled/bitcointest"
	"github.com/0xPolygon/polygon-edge/types"
	bitcoinwallet "github.com/Ethernal-Tech/bitcoin-infrastructure/wallet"
	"github.com/Ethernal-Tech/ethgo/abi"
	"github.com/hashicorp/go-hclog"
	"github.com/stretchr/testify/require"
)

// The Validators contract of the apex-bridge-smartcontracts branch feat/btc-integration
// (commit aefde26934f4d39d17798310ae33d5188edf7e46, compiled with solc 0.8.24, viaIR, optimizer 150
// runs, evm paris) is executed by Blade's own EVM and state transition. Its calls to 0x2080
// reach the real precompile through the same path as in a node: the call gas that the
// contract computes must be enough, and the answer is the contract's own.
// fixtures/bitcoin_validators_runtime.hex is the deployedBytecode of its artifact.

var (
	validatorsAddr = types.StringToAddress("0xABEF000000000000000000000000000000000015")
	registration   = types.StringToAddress("0xABEF000000000000000000000000000000000099")
	contractOwner  = types.StringToAddress("0x1001")
	contractAdmin  = types.StringToAddress("0x1002")
	caller         = types.StringToAddress("0x1003")

	validatorAddrs = []types.Address{
		types.StringToAddress("0x2001"), types.StringToAddress("0x2002"),
		types.StringToAddress("0x2003"), types.StringToAddress("0x2004"),
	}

	methodInitialize = abi.MustNewMethod("function initialize(address owner, address upgradeAdmin, address[] validators)")
	methodSetAdd     = abi.MustNewMethod("function setAdditionalDependenciesAndSync(address registration)")
	methodSetChain   = abi.MustNewMethod("function setValidatorsChainData(uint8 chainId, " +
		"tuple(address addr, tuple(uint256[4] key) data, bytes keySignature, bytes keyFeeSignature)[] chainDatas)")
	methodIsValid = abi.MustNewMethod(
		"function isBitcoinSignatureValid(bytes data, bytes signature, bytes32 key, bool isTx) returns (bool)")
	methodAreValid = abi.MustNewMethod("function areBitcoinSignaturesValid(uint8 chainId, bytes txRaw, " +
		"bytes signature, bytes signatureFee, address validator) returns (bool)")
)

const bitcoinChainID = uint8(6)

type validatorsContract struct {
	t          *testing.T
	transition *state.Transition
}

func (v *validatorsContract) call(from types.Address, method *abi.Method, args ...interface{}) (bool, uint64, error) {
	v.t.Helper()

	input, err := method.Encode(args)
	require.NoError(v.t, err)

	const gasLimit = 30_000_000

	res := v.transition.Call2(from, validatorsAddr, input, big.NewInt(0), gasLimit)
	if res.Err != nil {
		return false, 0, res.Err
	}

	if method.Outputs != nil && len(method.Outputs.TupleElems()) > 0 {
		require.Len(v.t, res.ReturnValue, 32)
	}

	return len(res.ReturnValue) == 32 && res.ReturnValue[31] == 1, gasLimit - res.GasLeft, nil
}

func newValidatorsContract(t *testing.T, f *bitcointest.Fixture) *validatorsContract {
	t.Helper()

	raw, err := os.ReadFile("fixtures/bitcoin_validators_runtime.hex")
	require.NoError(t, err)

	code, err := hex.DecodeString(strings.TrimSpace(string(raw)))
	require.NoError(t, err)

	alloc := map[types.Address]*chain.GenesisAccount{
		validatorsAddr: {Code: code, Balance: big.NewInt(0)},
		registration:   {Code: []byte{0x00}, Balance: big.NewInt(0)}, // setAdditionalDependenciesAndSync wants a contract
		caller:         {Balance: big.NewInt(1e18)},
	}

	st := itrie.NewState(itrie.NewMemoryStorage())
	ex := state.NewExecutor(&chain.Params{
		Forks:        chain.AllForksEnabled,
		BurnContract: map[uint64]types.Address{0: types.ZeroAddress},
	}, st, hclog.NewNullLogger())

	root, err := ex.WriteGenesis(alloc, types.Hash{})
	require.NoError(t, err)

	ex.GetHash = func(*types.Header) state.GetHashByNumber { return func(uint64) types.Hash { return root } }

	transition, err := ex.BeginTxn(root, &types.Header{}, types.ZeroAddress)
	require.NoError(t, err)

	v := &validatorsContract{t: t, transition: transition}

	// the real precompile has to exist at the address the contract calls
	require.Equal(t, "0x0000000000000000000000000000000000002080", contracts.BitcoinVerifySignaturePrecompile.String())

	_, _, err = v.call(caller, methodInitialize, contractOwner, contractAdmin, validatorAddrs[:len(f.Wallets)])
	require.NoError(t, err)

	_, _, err = v.call(contractAdmin, methodSetAdd, registration)
	require.NoError(t, err)

	chainDatas := make([]map[string]interface{}, len(f.Wallets))

	for i := range f.Wallets {
		payment, fee := f.PaymentKey(i), f.FeeKey(i)

		chainDatas[i] = map[string]interface{}{
			"addr": validatorAddrs[i],
			"data": map[string]interface{}{
				"key": [4]*big.Int{new(big.Int).SetBytes(payment[:]), new(big.Int).SetBytes(fee[:]), big.NewInt(0), big.NewInt(0)},
			},
			"keySignature":    []byte{},
			"keyFeeSignature": []byte{},
		}
	}

	_, _, err = v.call(registration, methodSetChain, bitcoinChainID, chainDatas)
	require.NoError(t, err)

	return v
}

// requireGasUsed checks the exact gas a Validators call used: the gas the contract hands to the
// precompile, which the precompile charges in full, plus the contract's own work (ABI decoding,
// calldata, the call itself), which is deterministic for the pinned bytecode and given inputs.
// Any change of the precompile's gas formula, in either direction, changes the total.
func requireGasUsed(t *testing.T, used, precompileGas, contractOverhead uint64) {
	t.Helper()

	require.Equal(t, precompileGas+contractOverhead, used, "precompile %d, contract overhead %d", precompileGas, used-precompileGas)
}

func Test_BitcoinPrecompile_ValidatorsContract(t *testing.T) {
	f := bitcointest.New(t, 4, 3, 2)
	v := newValidatorsContract(t, f)

	payment, fee := f.Witnesses(t, 1)

	isValid := func(data, sig []byte, key [32]byte, isTx bool) (bool, uint64) {
		t.Helper()

		ok, gasUsed, err := v.call(caller, methodIsValid, data, sig, key, isTx)
		require.NoError(t, err)

		return ok, gasUsed
	}

	t.Run("proof of possession", func(t *testing.T) {
		// Registration.sol passes the 32-byte registration message hash
		msg := bytes32("registration message of validator 1")

		sig, err := f.Wallets[1].MultiSig.SignPoP(msg)
		require.NoError(t, err)

		ok, gasUsed := isValid(msg, sig, f.PaymentKey(1), false)
		require.True(t, ok)
		requireGasUsed(t, gasUsed, 30_000, 4_658) // the precompile charged its 30,000

		ok, _ = isValid(bytes32("another message"), sig, f.PaymentKey(1), false)
		require.False(t, ok)

		// a message that is not 32 bytes is false, whatever it is signed with
		for _, size := range []int{0, 31, 33, 64, 4096} {
			long := make([]byte, size)

			longSig, err := f.Wallets[1].MultiSig.SignPoP(long)
			require.NoError(t, err)

			ok, _ = isValid(long, longSig, f.PaymentKey(1), false)
			require.False(t, ok, "size %d", size)
		}

		ok, _ = isValid(msg, sig, f.PaymentKey(2), false)
		require.False(t, ok)

		// signed with the fee key, checked against the payment key
		feeSig, err := f.Wallets[1].Fee.SignPoP(msg)
		require.NoError(t, err)

		ok, _ = isValid(msg, feeSig, f.PaymentKey(1), false)
		require.False(t, ok)

		ok, _ = isValid(msg, feeSig, f.FeeKey(1), false)
		require.True(t, ok)
	})

	t.Run("payment and fee witness", func(t *testing.T) {
		ok, gasUsed := isValid(f.Record, payment, f.PaymentKey(1), true)
		require.True(t, ok)
		requireGasUsed(t, gasUsed, 30_000+3*3_500, 2_818) // 3 bridging inputs

		ok, gasUsed = isValid(f.Record, fee, f.FeeKey(1), true)
		require.True(t, ok)
		requireGasUsed(t, gasUsed, 30_000+4*3_500, 2_830) // 2 fee inputs of b and 2 of cancel_b
	})

	t.Run("invalid witnesses", func(t *testing.T) {
		corrupted := append([]byte{}, payment...)
		corrupted[len(corrupted)-1] ^= 1

		ok, _ := isValid(f.Record, corrupted, f.PaymentKey(1), true)
		require.False(t, ok)

		ok, _ = isValid(f.Record, payment, f.FeeKey(1), true) // key mismatch is caught by the contract
		require.False(t, ok)

		ok, _ = isValid(f.Record, fee, f.PaymentKey(1), true)
		require.False(t, ok)

		// the same batch with another locktime in b: the signatures commit to it
		other := bitcointest.New(t, 4, 3, 2)
		other.Batch.Tx.LockTime++

		wrongRecord, err := bitcoinwallet.EncodeBatch(other.Batch)
		require.NoError(t, err)

		ok, _ = isValid(wrongRecord, payment, f.PaymentKey(1), true)
		require.False(t, ok)

		// the contract rejects these without calling the precompile; they stay false
		ok, _ = isValid(f.Record, payment[:len(payment)-1], f.PaymentKey(1), true)
		require.False(t, ok)
	})

	t.Run("areBitcoinSignaturesValid", func(t *testing.T) {
		for i := range f.Wallets {
			p, fw := f.Witnesses(t, i)

			ok, _, err := v.call(caller, methodAreValid, bitcoinChainID, f.Record, p, fw, validatorAddrs[i])
			require.NoError(t, err)
			require.True(t, ok, "validator %d", i)
		}

		p1, f1 := f.Witnesses(t, 1)
		p2, _ := f.Witnesses(t, 2)

		// another validator's payment witness, swapped witnesses, a missing fee witness
		for name, args := range map[string][]interface{}{
			"other validator's payment": {p2, f1},
			"swapped":                   {f1, p1},
			"fee witness twice":         {f1, f1},
			"empty fee witness":         {p1, []byte{}},
		} {
			ok, _, err := v.call(caller, methodAreValid, bitcoinChainID, f.Record, args[0], args[1], validatorAddrs[1])
			require.NoError(t, err, name)
			require.False(t, ok, name)
		}
	})
}

// A witness with 72 signatures (the largest of a 4-validator batch) is charged 282,000 gas by the
// contract; the precompile must accept exactly that.
func Test_BitcoinPrecompile_ValidatorsContract_LargeWitness(t *testing.T) {
	f := bitcointest.New(t, 4, 72, 1)
	v := newValidatorsContract(t, f)

	payment, fee := f.Witnesses(t, 0)
	require.Equal(t, 72, int(payment[32]))

	ok, gasUsed, err := v.call(caller, methodAreValid, bitcoinChainID, f.Record, payment, fee, validatorAddrs[0])
	require.NoError(t, err)
	require.True(t, ok)
	requireGasUsed(t, gasUsed, 30_000+72*3_500+30_000+2*3_500, 11_465)
}

// AD-1275: the contract takes the record as bytes, so a batch with runes needs no change of it. The gas it
// passes is enough for a batch with many rune receivers too.
func Test_BitcoinPrecompile_ValidatorsContract_Runes(t *testing.T) {
	for _, receivers := range []int{2, 150} {
		f := bitcointest.NewRunes(t, 4, receivers)
		v := newValidatorsContract(t, f)

		for i := range f.Wallets {
			payment, fee := f.Witnesses(t, i)

			ok, _, err := v.call(caller, methodAreValid, bitcoinChainID, f.Record, payment, fee, validatorAddrs[i])
			require.NoError(t, err)
			require.True(t, ok, "%d receivers, validator %d", receivers, i)

			// without the runestone the runes would go to the first output
			tx := f.Batch.Tx.Copy()
			tx.TxOut[f.RunestoneIndex(t)].PkScript = []byte{0x6a}

			record, payment := f.WithTx(t, tx, i)

			ok, _, err = v.call(caller, methodIsValid, record, payment, f.PaymentKey(i), true)
			require.NoError(t, err)
			require.False(t, ok, "%d receivers, validator %d", receivers, i)
		}
	}
}

// bytes32 returns the sha256 of s, a 32-byte message like the registration message hash.
func bytes32(s string) []byte {
	h := sha256.Sum256([]byte(s))

	return h[:]
}
