package btcfw

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TestFillBlocks checks that each filler takes a block, and that a transaction which pays less than the
// fillers waits for all of them while one that pays more does not.
func TestFillBlocks(t *testing.T) {
	if err := CheckBitcoindBinary(); err != nil {
		t.Skip(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	node, err := StartNode(t, NodeConfig{ExtraArgs: SmallBlocksArgs()})
	require.NoError(t, err)

	coins, err := node.NewBlockFillers(ctx, 3)
	require.NoError(t, err)

	addr, err := NewReceiveAddress(ScriptClassP2WPKH, node.Network())
	require.NoError(t, err)

	payCoins := make([]WalletCoin, 2)

	for i := range payCoins {
		payCoins[i], err = node.NewWalletCoin(ctx, ScriptClassP2WPKH, 100_000)
		require.NoError(t, err)
	}

	pays := func(coin WalletCoin, feeRate float64) string {
		// one input and one output are 110 vB
		txid, err := node.SendCoins(ctx, []WalletCoin{coin},
			[]RawOutput{{Address: addr, Sats: 100_000 - int64(110*feeRate)}})
		require.NoError(t, err)

		return txid
	}

	const feeRate = 5

	fillers, err := node.FillBlocks(ctx, coins, feeRate)
	require.NoError(t, err)

	more := pays(payCoins[0], 2*feeRate)

	_, err = node.Mine(ctx, 1)
	require.NoError(t, err)

	confirmations, err := node.TxConfirmations(ctx, more)
	require.NoError(t, err)
	require.EqualValues(t, 1, confirmations)

	mempool, err := node.Mempool(ctx)
	require.NoError(t, err)
	require.ElementsMatch(t, fillers, mempool, "no room for a filler next to it")

	less := pays(payCoins[1], feeRate/2.0)

	for i := range fillers {
		_, err := node.Mine(ctx, 1)
		require.NoError(t, err)

		mempool, err := node.Mempool(ctx)
		require.NoError(t, err)
		require.Len(t, mempool, len(fillers)-i, "one filler a block")
		require.Contains(t, mempool, less)
	}

	_, err = node.Mine(ctx, 1)
	require.NoError(t, err)

	mempool, err = node.Mempool(ctx)
	require.NoError(t, err)
	require.Empty(t, mempool)
}
