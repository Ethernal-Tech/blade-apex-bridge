package state

import (
	"math/big"
	"testing"

	"github.com/0xPolygon/polygon-edge/chain"
	"github.com/0xPolygon/polygon-edge/contracts"
	"github.com/0xPolygon/polygon-edge/state/runtime"
	"github.com/0xPolygon/polygon-edge/state/runtime/evm"
	"github.com/0xPolygon/polygon-edge/types"
	"github.com/hashicorp/go-hclog"
	"github.com/stretchr/testify/require"
)

// callCode returns the code of a contract that CALLs address with no value, no data and no gas
// (zero gas is forwarded, so what it costs is the call itself: cold or warm access plus the
// account creation rules).
func callCode(address types.Address) []byte {
	code := []byte{
		uint8(evm.PUSH1), 0x0, uint8(evm.DUP1), uint8(evm.DUP1), uint8(evm.DUP1), uint8(evm.DUP1),
		0x73, // PUSH20
	}

	code = append(code, address.Bytes()...)

	return append(code, uint8(evm.PUSH1), 0x0, uint8(evm.CALL), uint8(evm.POP))
}

// transitionAt returns a transition under the given forks with a contract that calls target.
func transitionAt(t *testing.T, forks chain.ForksInTime, target types.Address) (*Transition, types.Address) {
	t.Helper()

	contract := types.BytesToAddress([]byte("contract"))
	snapshot := newStateWithPreState(nil)
	txn := newTxn(snapshot)
	txn.SetCode(contract, callCode(target))

	transition := NewTransition(hclog.NewNullLogger(), forks, snapshot, txn)
	transition.accessList = runtime.NewAccessList()
	transition.PopulateAccessList(transition.ctx.Origin, &contract, nil)

	return transition, contract
}

func gasOfCallTo(t *testing.T, forks chain.ForksInTime, target types.Address) uint64 {
	t.Helper()

	transition, contract := transitionAt(t, forks, target)

	res := transition.Call2(transition.ctx.Origin, contract, nil, big.NewInt(0), 1_000_000)
	require.NoError(t, res.Err)

	return res.GasUsed
}

// AD-1267: before its fork the Bitcoin precompile address must behave exactly as on a binary
// without the precompile (not callable, not warm), or the chain splits during an upgrade.
func Test_BitcoinPrecompileFork(t *testing.T) {
	post := chain.AllForksEnabled.At(0)
	require.True(t, post.BitcoinPrecompile, "the fork is active in AllForksEnabled from block 0")

	pre := post
	pre.BitcoinPrecompile = false

	bitcoin := contracts.BitcoinVerifySignaturePrecompile
	// an address that is no precompile anywhere, next to the Bitcoin one
	control := types.StringToAddress("0x2081")
	// an existing precompile (sha256)
	sha256 := types.StringToAddress("0x2")

	t.Run("before the fork 0x2080 is cold and costs what any other address costs", func(t *testing.T) {
		// this is the gas of a binary that has no Bitcoin precompile: the address is not warm
		old := gasOfCallTo(t, pre, control)

		require.Equal(t, old, gasOfCallTo(t, pre, bitcoin))
		require.Greater(t, old, gasOfCallTo(t, pre, sha256), "a precompile is warm, the control is cold")
	})

	t.Run("before the fork 0x2080 is not in the access list", func(t *testing.T) {
		transition, contract := transitionAt(t, pre, bitcoin)

		require.False(t, transition.accessList.ContainsAddress(bitcoin))
		require.True(t, transition.accessList.ContainsAddress(contract))
		require.True(t, transition.accessList.ContainsAddress(sha256))
	})

	t.Run("before the fork a call to 0x2080 succeeds with no output, as to any empty account", func(t *testing.T) {
		for _, target := range []types.Address{bitcoin, control} {
			transition, _ := transitionAt(t, pre, target)

			res := transition.Call2(transition.ctx.Origin, target, []byte{1, 2, 3}, big.NewInt(0), 1_000_000)
			require.NoError(t, res.Err)
			require.Empty(t, res.ReturnValue)
			require.Equal(t, uint64(0), res.GasUsed)
		}
	})

	t.Run("after the fork 0x2080 is a warm precompile", func(t *testing.T) {
		transition, _ := transitionAt(t, post, bitcoin)

		require.True(t, transition.accessList.ContainsAddress(bitcoin))
		require.Equal(t, gasOfCallTo(t, post, sha256), gasOfCallTo(t, post, bitcoin))
		require.Less(t, gasOfCallTo(t, post, bitcoin), gasOfCallTo(t, pre, bitcoin))
	})

	t.Run("after the fork a call to 0x2080 runs the precompile", func(t *testing.T) {
		transition, _ := transitionAt(t, post, bitcoin)

		// not an ABI encoding: the precompile answers with its input error, and the base gas
		res := transition.Call2(transition.ctx.Origin, bitcoin, []byte{1, 2, 3}, big.NewInt(0), 1_000_000)
		require.ErrorIs(t, res.Err, runtime.ErrInvalidInputData)

		res = transition.Call2(transition.ctx.Origin, bitcoin, []byte{1, 2, 3}, big.NewInt(0), 29_999)
		require.ErrorIs(t, res.Err, runtime.ErrOutOfGas)
	})

	t.Run("the fork is named and activated by the chain config", func(t *testing.T) {
		forks := chain.Forks{chain.Homestead: chain.NewFork(0), chain.Berlin: chain.NewFork(0)}
		require.False(t, forks.At(100).BitcoinPrecompile, "a genesis without the fork has it inactive")

		forks.SetFork(chain.BitcoinPrecompile, chain.NewFork(50))
		require.False(t, forks.At(49).BitcoinPrecompile)
		require.True(t, forks.At(50).BitcoinPrecompile)
		require.Equal(t, "bitcoinPrecompile", chain.BitcoinPrecompile)
	})
}
