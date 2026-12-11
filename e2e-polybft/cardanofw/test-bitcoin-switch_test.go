package cardanofw

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// the chains the switch tests enable
var switchTestChains = []ChainID{
	ChainIDPrime, ChainIDVector, ChainIDCardano, ChainIDNexus, ChainIDSolana,
}

func newBitcoinSwitchSystem(inValidatorComponents bool) *ApexSystem {
	bitcoin := NewBitcoinChainConfig(true)
	bitcoin.InValidatorComponents = inValidatorComponents

	return &ApexSystem{
		Config: &ApexSystemConfig{
			PrimeConfig:   NewPrimeChainConfig(),
			VectorConfig:  NewVectorChainConfig(),
			CardanoConfig: NewCardanoChainConfig(true),
			NexusConfig:   NewNexusChainConfig(true),
			PolygonConfig: NewPolygonChainConfig(false), // disabled: it must stay out
			SolanaConfig:  NewSolanaChainConfig(true),
			BitcoinConfig: bitcoin,
		},
		EcosystemTokens: map[uint16]string{},
	}
}

func TestBitcoinSwitchOff(t *testing.T) {
	t.Parallel()

	a := newBitcoinSwitchSystem(false)

	mintsBefore := len(a.Config.NexusConfig.MintTokens)
	custodialBefore := a.Config.PrimeConfig.CustodialAddressGeneration
	fundRelayerBefore := a.Config.PrimeConfig.FundRelayerAmount

	a.Config.addWrappedBitcoin()

	for _, cfg := range []*TestCardanoChainConfig{a.Config.PrimeConfig, a.Config.VectorConfig, a.Config.CardanoConfig} {
		require.NotContains(t, cfg.MintableTokens, WBTCTokenID)
	}

	require.Len(t, a.Config.NexusConfig.MintTokens, mintsBefore)
	require.NotContains(t, a.Config.SolanaConfig.MintableTokens, WBTCTokenID)
	require.Equal(t, custodialBefore, a.Config.PrimeConfig.CustodialAddressGeneration)
	require.Equal(t, fundRelayerBefore, a.Config.PrimeConfig.FundRelayerAmount)

	require.False(t, a.isBitcoinInValidatorComponents())
	require.NotContains(t, a.generateDirectionsConfigFile().Directions, ChainIDBitcoin)

	// even with the chain enabled, the bitcoin tokens are not in the ecosystem tokens
	for _, tok := range a.generateDirectionsConfigFile().EcosystemTokens {
		require.NotEqual(t, WBTCTokenID, tok.ID)
	}

	_, err := a.GetChainCurrencyID(ChainIDBitcoin)
	require.Error(t, err, "the bitcoin tokens are not set while the switch is off")
}

func TestBitcoinSwitchOn(t *testing.T) {
	t.Parallel()

	a := newBitcoinSwitchSystem(true)

	a.Config.addWrappedBitcoin()

	// the documented side effects on the enabled Cardano chains
	for _, cfg := range []*TestCardanoChainConfig{a.Config.PrimeConfig, a.Config.VectorConfig, a.Config.CardanoConfig} {
		require.Equal(t, WBTCTokenName, cfg.MintableTokens[WBTCTokenID])
		require.True(t, cfg.CustodialAddressGeneration)
		require.NotZero(t, cfg.FundRelayerAmount)
	}

	require.Contains(t, a.Config.NexusConfig.MintTokens, EVMTokenInfo{ID: WBTCTokenID, Name: WBTCTokenName, Symbol: WBTCTokenName})
	require.NotContains(t, a.Config.PolygonConfig.MintTokens, EVMTokenInfo{ID: WBTCTokenID, Name: WBTCTokenName, Symbol: WBTCTokenName})
	require.Equal(t, WBTCTokenName, a.Config.SolanaConfig.MintableTokens[WBTCTokenID])

	a.addBitcoinDirections()

	infos := map[ChainID]struct {
		dest   map[ChainID][]Direction
		tokens map[uint16]Token
	}{
		ChainIDPrime:   {a.PrimeInfo.DestChain, a.PrimeInfo.Tokens},
		ChainIDVector:  {a.VectorInfo.DestChain, a.VectorInfo.Tokens},
		ChainIDCardano: {a.CardanoInfo.DestChain, a.CardanoInfo.Tokens},
		ChainIDNexus:   {a.NexusInfo.DestChain, a.NexusInfo.Tokens},
		ChainIDSolana:  {a.SolanaInfo.DestChain, a.SolanaInfo.Tokens},
	}

	require.Equal(t, BTCTokenName, a.EcosystemTokens[BTCTokenID])
	require.Equal(t, WBTCTokenName, a.EcosystemTokens[WBTCTokenID])
	require.True(t, a.BitcoinInfo.Tokens[BTCTokenID].LockUnlock)

	for _, chain := range switchTestChains {
		out, ok := a.BitcoinInfo.DestChain[chain]
		require.True(t, ok, "bitcoin has no direction to %s", chain)
		require.Equal(t, []Direction{{
			SourceTokenID: BTCTokenID, DestinationTokenID: WBTCTokenID, TrackSource: true, TrackDestination: true,
		}}, out, chain)

		in := infos[chain].dest[ChainIDBitcoin]
		require.Equal(t, []Direction{{
			SourceTokenID: WBTCTokenID, DestinationTokenID: BTCTokenID, TrackSource: true, TrackDestination: true,
		}}, in, chain)

		require.Contains(t, infos[chain].tokens, WBTCTokenID, chain)
	}

	// the disabled chain is in neither direction
	require.NotContains(t, a.BitcoinInfo.DestChain, ChainIDPolygon)
	require.NotContains(t, a.PolygonInfo.DestChain, ChainIDBitcoin)
	require.Len(t, a.BitcoinInfo.DestChain, len(switchTestChains))

	require.Contains(t, a.generateDirectionsConfigFile().Directions, ChainIDBitcoin)

	id, err := a.GetChainCurrencyID(ChainIDBitcoin)
	require.NoError(t, err)
	require.Equal(t, BTCTokenID, id)
}

func TestWithBitcoinOptionsNilConfig(t *testing.T) {
	t.Parallel()

	cfg := &ApexSystemConfig{}

	for _, opt := range []ApexSystemOptions{
		WithBitcoinMineInterval(0),
		WithBitcoinConfirmationBlockCount(3),
		WithBitcoinInValidatorComponents(true),
		WithBitcoinEnabled(true),
	} {
		require.NotPanics(t, func() { opt(cfg) })
	}

	require.True(t, cfg.BitcoinConfig.IsEnabled)
	require.True(t, cfg.BitcoinConfig.InValidatorComponents)
	require.EqualValues(t, 3, cfg.BitcoinConfig.ConfirmationBlockCount)
	require.NotEmpty(t, cfg.BitcoinConfig.TreasuryAddress)
}
