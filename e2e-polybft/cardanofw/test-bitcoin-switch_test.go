package cardanofw

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// the chains the switch tests enable
var switchTestChains = []ChainID{
	ChainIDPrime, ChainIDVector, ChainIDCardano, ChainIDSolana,
	ChainIDNexus, ChainIDPolygon, ChainIDEthereum, ChainIDKatana, ChainIDSei, ChainIDArbitrum, ChainIDScroll,
}

func newBitcoinSwitchSystem(inValidatorComponents bool) *ApexSystem {
	bitcoin := NewBitcoinChainConfig(true)
	bitcoin.InValidatorComponents = inValidatorComponents

	return &ApexSystem{
		Config: &ApexSystemConfig{
			PrimeConfig:    NewPrimeChainConfig(),
			VectorConfig:   NewVectorChainConfig(),
			CardanoConfig:  NewCardanoChainConfig(true),
			NexusConfig:    NewNexusChainConfig(true),
			PolygonConfig:  NewPolygonChainConfig(true),
			EthereumConfig: NewEthereumChainConfig(true),
			KatanaConfig:   NewKatanaChainConfig(true),
			SeiConfig:      NewSeiChainConfig(true),
			ArbitrumConfig: NewArbitrumChainConfig(true),
			ScrollConfig:   NewScrollChainConfig(true),
			UnichainConfig: NewUnichainChainConfig(false), // disabled: it must stay out
			SolanaConfig:   NewSolanaChainConfig(true),
			BitcoinConfig:  bitcoin,
		},
		EcosystemTokens: map[uint16]string{},
	}
}

func TestBitcoinSwitchOff(t *testing.T) {
	t.Parallel()

	a := newBitcoinSwitchSystem(false)

	mintsBefore := map[*TestEVMChainConfig]int{}
	for _, cfg := range a.evmConfigs() {
		mintsBefore[cfg] = len(cfg.MintTokens)
	}

	custodialBefore := a.Config.PrimeConfig.CustodialAddressGeneration
	fundRelayerBefore := a.Config.PrimeConfig.FundRelayerAmount

	a.Config.addWrappedBitcoin()

	for _, cfg := range []*TestCardanoChainConfig{a.Config.PrimeConfig, a.Config.VectorConfig, a.Config.CardanoConfig} {
		require.NotContains(t, cfg.MintableTokens, WBTCTokenID)
	}

	for _, cfg := range a.evmConfigs() {
		require.Len(t, cfg.MintTokens, mintsBefore[cfg])
	}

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

	wBTC := EVMTokenInfo{ID: WBTCTokenID, Name: WBTCTokenName, Symbol: WBTCTokenName}

	for _, cfg := range a.evmConfigs() {
		if cfg.IsEnabled {
			require.Contains(t, cfg.MintTokens, wBTC, cfg.ChainID)
		} else {
			require.NotContains(t, cfg.MintTokens, wBTC, cfg.ChainID)
		}
	}

	require.Equal(t, WBTCTokenName, a.Config.SolanaConfig.MintableTokens[WBTCTokenID])

	a.addBitcoinDirections()

	infos := map[ChainID]struct {
		dest   map[ChainID][]Direction
		tokens map[uint16]Token
	}{
		ChainIDPrime:    {a.PrimeInfo.DestChain, a.PrimeInfo.Tokens},
		ChainIDVector:   {a.VectorInfo.DestChain, a.VectorInfo.Tokens},
		ChainIDCardano:  {a.CardanoInfo.DestChain, a.CardanoInfo.Tokens},
		ChainIDNexus:    {a.NexusInfo.DestChain, a.NexusInfo.Tokens},
		ChainIDPolygon:  {a.PolygonInfo.DestChain, a.PolygonInfo.Tokens},
		ChainIDEthereum: {a.EthereumInfo.DestChain, a.EthereumInfo.Tokens},
		ChainIDKatana:   {a.KatanaInfo.DestChain, a.KatanaInfo.Tokens},
		ChainIDSei:      {a.SeiInfo.DestChain, a.SeiInfo.Tokens},
		ChainIDArbitrum: {a.ArbitrumInfo.DestChain, a.ArbitrumInfo.Tokens},
		ChainIDScroll:   {a.ScrollInfo.DestChain, a.ScrollInfo.Tokens},
		ChainIDSolana:   {a.SolanaInfo.DestChain, a.SolanaInfo.Tokens},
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
	require.NotContains(t, a.BitcoinInfo.DestChain, ChainIDUnichain)
	require.NotContains(t, a.UnichainInfo.DestChain, ChainIDBitcoin)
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

// evmConfigs returns every EVM chain config of the system, enabled or not.
func (a *ApexSystem) evmConfigs() []*TestEVMChainConfig {
	c := a.Config

	return []*TestEVMChainConfig{
		c.NexusConfig, c.PolygonConfig, c.EthereumConfig, c.KatanaConfig,
		c.SeiConfig, c.ArbitrumConfig, c.ScrollConfig, c.UnichainConfig,
	}
}
