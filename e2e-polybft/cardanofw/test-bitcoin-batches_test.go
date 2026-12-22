package cardanofw

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestScriptAndSats(t *testing.T) {
	t.Parallel()

	cases := map[string]int64{
		"0.00000001":    1,
		"0.00000240":    240,
		"0.1":           10_000_000,
		"1.23456789":    123_456_789,
		"20999999.9769": 2_099_999_997_690_000,
	}

	for value, want := range cases {
		script, got, err := scriptAndSats("6a0c", json.Number(value))
		require.NoError(t, err, value)
		require.Equal(t, want, got, value)
		require.Equal(t, []byte{0x6a, 0x0c}, script)
	}

	_, _, err := scriptAndSats("zz", json.Number("1"))
	require.Error(t, err)

	_, _, err = scriptAndSats("6a", json.Number("x"))
	require.Error(t, err)
}

func TestBridgeSpendsWithoutNode(t *testing.T) {
	t.Parallel()

	chain, err := NewTestBitcoinChain(NewBitcoinChainConfig(true))
	require.NoError(t, err)

	_, err = chain.(*TestBitcoinChain).BridgeSpends(context.Background())
	require.ErrorIs(t, err, errBitcoinNodeNotRunning)

	require.EqualValues(t, 760, BitcoinBridgeSpend{InputSats: 10_000, OutputSats: 9_240}.NetworkFeeSats())
}
