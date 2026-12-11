package cardanofw

import (
	"math/big"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSatoshiConversions(t *testing.T) {
	t.Parallel()

	oneBTCInWei := new(big.Int).Exp(big.NewInt(10), big.NewInt(18), nil)

	require.Zero(t, oneBTCInWei.Cmp(SatToWei(BtcToSat(big.NewInt(1)))))
	require.Zero(t, oneBTCInWei.Cmp(BtcToWei(big.NewInt(1))))
	require.Zero(t, big.NewInt(1).Cmp(WeiToBtc(oneBTCInWei)))
	require.Zero(t, big.NewInt(100_000_000).Cmp(WeiToSat(oneBTCInWei)))
	require.Zero(t, big.NewInt(1).Cmp(SatToBtc(big.NewInt(100_000_000))))

	// less than a satoshi is rounded down
	require.Zero(t, big.NewInt(0).Cmp(WeiToSat(big.NewInt(9_999_999_999))))
}

func TestWBTCDecimals(t *testing.T) {
	t.Parallel()

	require.EqualValues(t, 8, WBTCDecimals(ChainIDBitcoin))
	require.EqualValues(t, 6, WBTCDecimals(ChainIDPrime))
	require.EqualValues(t, 6, WBTCDecimals(ChainIDVector))
	require.EqualValues(t, 6, WBTCDecimals(ChainIDCardano))
	require.EqualValues(t, 9, WBTCDecimals(ChainIDSolana))
	require.EqualValues(t, 18, WBTCDecimals(ChainIDNexus))
	require.EqualValues(t, 18, WBTCDecimals(ChainIDEthereum))

	oneBTCInWei := BtcToWei(big.NewInt(1))

	// 1 BTC is 10^8 sat, 10^6 dfm, 10^9 lamports and 10^18 wei
	for chain, want := range map[string]int64{
		ChainIDBitcoin: 100_000_000,
		ChainIDPrime:   1_000_000,
		ChainIDSolana:  1_000_000_000,
	} {
		require.Zero(t, big.NewInt(want).Cmp(WeiToWBTCAmount(chain, oneBTCInWei)), chain)
		require.Zero(t, oneBTCInWei.Cmp(WBTCAmountToWei(chain, big.NewInt(want))), chain)
	}

	require.Zero(t, oneBTCInWei.Cmp(WeiToWBTCAmount(ChainIDNexus, oneBTCInWei)))
}

func TestBitcoinChainIDs(t *testing.T) {
	t.Parallel()

	require.EqualValues(t, 13, ChainIDToInt(ChainIDBitcoin))
	require.True(t, IsBitcoinChain(ChainIDBitcoin))
	require.False(t, IsBitcoinChain(ChainIDPrime))
	require.EqualValues(t, 3, ChainTypeBitcoin)
}

func TestBitcoinIsOffByDefault(t *testing.T) {
	t.Parallel()

	require.False(t, getDefaultSkylineSystemConfig().BitcoinConfig.IsEnabled)
	require.False(t, getDefaultApexSystemConfig().BitcoinConfig.IsEnabled)
	require.False(t, NewBitcoinChainConfig(false).InValidatorComponents)

	base := getDefaultSkylineSystemConfig().ServiceCount()

	config := getDefaultSkylineSystemConfig()
	WithBitcoinEnabled(true)(config)
	require.Equal(t, base+1, config.ServiceCount())
}
