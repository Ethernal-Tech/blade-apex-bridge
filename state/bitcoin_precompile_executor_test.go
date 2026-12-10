package state_test

import (
	"crypto/sha256"
	"math/big"
	"testing"

	"github.com/0xPolygon/polygon-edge/chain"
	"github.com/0xPolygon/polygon-edge/contracts"
	"github.com/0xPolygon/polygon-edge/state"
	itrie "github.com/0xPolygon/polygon-edge/state/immutable-trie"
	"github.com/0xPolygon/polygon-edge/types"
	bitcoinwallet "github.com/Ethernal-Tech/bitcoin-infrastructure/wallet"
	"github.com/Ethernal-Tech/ethgo/abi"
	"github.com/hashicorp/go-hclog"
	"github.com/stretchr/testify/require"
)

// AD-1267: the same transaction to 0x2080 is run through Executor.BeginTxn and Apply on a chain
// whose bitcoinPrecompile fork starts at block N. At N-1 the address must behave exactly as an
// address that was never a precompile, at N it is the precompile.
func Test_BitcoinPrecompileFork_Executor(t *testing.T) {
	const activation = uint64(10)

	key, err := bitcoinwallet.NewKey(sha256Sum("executor-test-key"))
	require.NoError(t, err)

	message := sha256Sum("registration message hash")

	sig, err := key.SignPoP(message)
	require.NoError(t, err)

	pubKey := key.PublicKey()

	input, err := abi.MustNewType("tuple(bytes, bytes, bytes32, bool)").Encode(map[string]interface{}{
		"0": message, "1": sig, "2": [32]byte(pubKey), "3": false,
	})
	require.NoError(t, err)

	sender := types.StringToAddress("0x1001")
	alloc := map[types.Address]*chain.GenesisAccount{sender: {Balance: big.NewInt(1e18)}}

	forks := chain.Forks{
		chain.Homestead: chain.NewFork(0), chain.EIP150: chain.NewFork(0), chain.EIP155: chain.NewFork(0),
		chain.EIP158: chain.NewFork(0), chain.Byzantium: chain.NewFork(0), chain.Constantinople: chain.NewFork(0),
		chain.Petersburg: chain.NewFork(0), chain.Istanbul: chain.NewFork(0), chain.Berlin: chain.NewFork(0),
		chain.EIP3607:           chain.NewFork(0),
		chain.BitcoinPrecompile: chain.NewFork(activation),
	}

	executor := state.NewExecutor(&chain.Params{Forks: &forks}, itrie.NewState(itrie.NewMemoryStorage()), hclog.NewNullLogger())

	root, err := executor.WriteGenesis(alloc, types.Hash{})
	require.NoError(t, err)

	executor.GetHash = func(*types.Header) state.GetHashByNumber { return func(uint64) types.Hash { return root } }

	// apply runs one transaction to the address at the block and returns its result
	apply := func(block uint64, to types.Address) (gasUsed uint64, output []byte, failed bool) {
		t.Helper()

		transition, err := executor.BeginTxn(root, &types.Header{Number: block, GasLimit: 10_000_000}, types.ZeroAddress)
		require.NoError(t, err)

		tx := types.NewTx(types.NewLegacyTx(
			types.WithFrom(sender), types.WithTo(&to), types.WithInput(input),
			types.WithGas(1_000_000), types.WithGasPrice(big.NewInt(0)), types.WithNonce(0),
		))

		res, err := transition.Apply(tx)
		require.NoError(t, err)

		return res.GasUsed, res.ReturnValue, res.Failed()
	}

	// an address that is not a precompile at any block, next to 0x2080
	control := types.StringToAddress("0x2081")

	t.Run("block N-1: gas and output are those of any non-precompile address", func(t *testing.T) {
		gas, out, failed := apply(activation-1, contracts.BitcoinVerifySignaturePrecompile)
		controlGas, controlOut, controlFailed := apply(activation-1, control)

		require.False(t, failed)
		require.False(t, controlFailed)
		require.Empty(t, out)
		require.Empty(t, controlOut)
		require.Equal(t, controlGas, gas)
	})

	t.Run("block N: the precompile runs and charges its gas", func(t *testing.T) {
		before, _, _ := apply(activation-1, contracts.BitcoinVerifySignaturePrecompile)

		gas, out, failed := apply(activation, contracts.BitcoinVerifySignaturePrecompile)

		require.False(t, failed)
		require.Equal(t, trueABI(t), out)
		require.Equal(t, before+30_000, gas)

		// every later block too, and the control address is unaffected
		gas, out, _ = apply(activation+1000, contracts.BitcoinVerifySignaturePrecompile)
		require.Equal(t, trueABI(t), out)
		require.Equal(t, before+30_000, gas)

		controlGas, controlOut, _ := apply(activation, control)
		require.Empty(t, controlOut)
		require.Equal(t, before, controlGas)
	})
}

func sha256Sum(s string) []byte {
	h := sha256.Sum256([]byte(s))

	return h[:]
}

func trueABI(t *testing.T) []byte {
	t.Helper()

	out, err := abi.MustNewType("bool").Encode(true)
	require.NoError(t, err)

	return out
}
