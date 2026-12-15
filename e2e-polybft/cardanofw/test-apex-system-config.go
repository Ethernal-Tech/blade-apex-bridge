package cardanofw

import (
	"encoding/hex"
	"fmt"
	"time"

	"github.com/0xPolygon/polygon-edge/types"
)

type ChainID = string
type TelemetryConfig = int
type CustomConfigHandler = func(apex *ApexSystem, mp map[string]interface{})

const (
	ChainIDPrime    ChainID = "prime"
	ChainIDVector   ChainID = "vector"
	ChainIDNexus    ChainID = "nexus"
	ChainIDPolygon  ChainID = "polygon"
	ChainIDEthereum ChainID = "ethereum"
	ChainIDKatana   ChainID = "katana"
	ChainIDSei      ChainID = "sei"
	ChainIDArbitrum ChainID = "arbitrum"
	ChainIDScroll   ChainID = "scroll"
	ChainIDUnichain ChainID = "unichain"
	ChainIDSolana   ChainID = "solana"
	ChainIDBitcoin  ChainID = "bitcoin"

	ChainIDCardano ChainID = "cardano"

	ChainTypeCardanoStr = "cardano"
	ChainTypeEVMStr     = "evm"

	RunRelayerOnValidatorID = 1

	NoTelemetry TelemetryConfig = iota
	PrometheusTelemetry
	PrometheusAndDataDogTelemetry
)

// Token IDs
// 6-13 token IDs are registered tokens used only on web
const (
	AP3XTokenID         uint16 = 1
	ADATokenID          uint16 = 2
	CAP3XTokenID        uint16 = 3
	XADATokenID         uint16 = 4
	USDTTokenID         uint16 = 5
	POLTokenID          uint16 = 14
	XPOLTokenID         uint16 = 15
	PAP3XTokenID        uint16 = 16
	CPOLTokenID         uint16 = 17
	KatanaETHTokenID    uint16 = 18
	CKatanaETHTokenID   uint16 = 19
	ETHTokenID          uint16 = 20
	CETHTokenID         uint16 = 21
	SEITokenID          uint16 = 22
	CSEITokenID         uint16 = 23
	ArbitrumETHTokenID  uint16 = 24
	CArbitrumETHTokenID uint16 = 25
	ScrollETHTokenID    uint16 = 26
	CScrollETHTokenID   uint16 = 27
	UnichainETHTokenID  uint16 = 28
	CUnichainETHTokenID uint16 = 29

	// not on testnet - only for local tests
	USDCTokenID  uint16 = 60017
	USDCxTokenID uint16 = 60018

	SOLTokenID   uint16 = 30
	WSOLTokenID  uint16 = 31
	ASOLTokenID  uint16 = 32
	SAP3XTokenID uint16 = 33
	VSTokenID    uint16 = 34
	NSTokenID    uint16 = 35
	VS1TokenID   uint16 = 36

	// BTCTokenID is the currency of the Bitcoin chain (locked and unlocked there), WBTCTokenID the
	// wrapped BTC minted on the other chains.
	BTCTokenID  uint16 = 40
	WBTCTokenID uint16 = 41
)

// Human readable token names
const (
	AP3XTokenName         = "AP3X"
	ADATokenName          = "ADA"
	CAP3XTokenName        = "cAP3X"
	XADATokenName         = "xADA"
	USDTTokenName         = "USDT"
	POLTokenName          = "POL"
	XPOLTokenName         = "xPOL"
	PAP3XTokenName        = "pAP3X"
	CPOLTokenName         = "cPOL"
	KatanaETHTokenName    = "KatanaETH"
	CKatanaETHTokenName   = "cKatanaETH"
	ETHTokenName          = "ETH"
	CETHTokenName         = "cETH"
	SEITokenName          = "SEI"
	CSEITokenName         = "cSEI"
	ArbitrumETHTokenName  = "ArbitrumETH"  //nolint:gosec
	CArbitrumETHTokenName = "cArbitrumETH" //nolint:gosec
	ScrollETHTokenName    = "ScrollETH"
	CScrollETHTokenName   = "cScrollETH"
	UnichainETHTokenName  = "UnichainETH"
	CUnichainETHTokenName = "cUnichainETH" //nolint:gosec

	USDCTokenName    = "USDC"
	USDCxTokenName   = "USDCx"
	SOLANATokenName  = "SOL"
	WSOLANATokenName = "wSOL"
	ASOLTokenName    = "xwSOL"
	SAP3XTokenName   = "sAP3X"
	VSTokenName      = "VS"
	NSTokenName      = "NS"
	VS1TokenName     = "VS1"
	WSOLMintAddress  = "So11111111111111111111111111111111111111112"
	BTCTokenName     = "BTC"
	WBTCTokenName    = "wBTC"

	// BitcoinCurrencyChainSpecific is the ChainSpecific value of the BTC currency token in the
	// direction config; it is the name apex-bridge's bitcointx.CurrencyTokenName fixes.
	BitcoinCurrencyChainSpecific = "btc"
)

type ApexSystemConfig struct {
	APIValidatorID int // -1 all validators
	APIPortStart   int
	APIKey         string

	TelemetryConfig        TelemetryConfig
	TargetOneClusterServer bool

	BladeValidatorCount int

	PrimeConfig   *TestCardanoChainConfig
	VectorConfig  *TestCardanoChainConfig
	CardanoConfig *TestCardanoChainConfig

	NexusConfig    *TestEVMChainConfig
	PolygonConfig  *TestEVMChainConfig
	EthereumConfig *TestEVMChainConfig
	KatanaConfig   *TestEVMChainConfig
	SeiConfig      *TestEVMChainConfig
	ArbitrumConfig *TestEVMChainConfig
	ScrollConfig   *TestEVMChainConfig
	UnichainConfig *TestEVMChainConfig

	SolanaConfig *TestSolanaChainConfig

	// BitcoinConfig is the Bitcoin regtest chain. It is disabled by default, so the other tests
	// do not change.
	BitcoinConfig *TestBitcoinChainConfig

	CustomOracleConfigHandler     CustomConfigHandler
	CustomRelayerConfigHandler    CustomConfigHandler
	CustomDirectionsConfigHandler CustomConfigHandler
	CustomChainIDsConfigHandler   CustomConfigHandler

	UserCnt                  uint
	UpdateAddressCountChains []ChainID
}

type ApexSystemOptions func(*ApexSystemConfig)

func WithAPIValidatorID(apiValidatorID int) ApexSystemOptions {
	return func(h *ApexSystemConfig) {
		h.APIValidatorID = apiValidatorID
	}
}

func WithAPIPortStart(apiPortStart int) ApexSystemOptions {
	return func(h *ApexSystemConfig) {
		h.APIPortStart = apiPortStart
	}
}

func WithAPIKey(apiKey string) ApexSystemOptions {
	return func(h *ApexSystemConfig) {
		h.APIKey = apiKey
	}
}

func WithCardanoEnabled(enabled bool) ApexSystemOptions {
	return func(h *ApexSystemConfig) {
		h.CardanoConfig.IsEnabled = enabled
	}
}

func WithNexusEnabled(enabled bool) ApexSystemOptions {
	return func(h *ApexSystemConfig) {
		h.NexusConfig.IsEnabled = enabled
	}
}

func WithPolygonEnabled(enabled bool) ApexSystemOptions {
	return func(h *ApexSystemConfig) {
		h.PolygonConfig.IsEnabled = enabled
	}
}

func WithEthereumEnabled(enabled bool) ApexSystemOptions {
	return func(h *ApexSystemConfig) {
		h.EthereumConfig.IsEnabled = enabled
	}
}

func WithKatanaEnabled(enabled bool) ApexSystemOptions {
	return func(h *ApexSystemConfig) {
		h.KatanaConfig.IsEnabled = enabled
	}
}

func WithSeiEnabled(enabled bool) ApexSystemOptions {
	return func(h *ApexSystemConfig) {
		h.SeiConfig.IsEnabled = enabled
	}
}

func WithArbitrumEnabled(enabled bool) ApexSystemOptions {
	return func(h *ApexSystemConfig) {
		h.ArbitrumConfig.IsEnabled = enabled
	}
}

func WithScrollEnabled(enabled bool) ApexSystemOptions {
	return func(h *ApexSystemConfig) {
		h.ScrollConfig.IsEnabled = enabled
	}
}

func WithUnichainEnabled(enabled bool) ApexSystemOptions {
	return func(h *ApexSystemConfig) {
		h.UnichainConfig.IsEnabled = enabled
	}
}

func WithTelemetryConfig(tc TelemetryConfig) ApexSystemOptions {
	return func(h *ApexSystemConfig) {
		h.TelemetryConfig = tc
	}
}

func WithTargetOneClusterServer(targetOneClusterServer bool) ApexSystemOptions {
	return func(h *ApexSystemConfig) {
		h.TargetOneClusterServer = targetOneClusterServer
	}
}

func WithPrimeConfig(config *TestCardanoChainConfig) ApexSystemOptions {
	return func(h *ApexSystemConfig) {
		h.PrimeConfig = config
	}
}

func WithVectorConfig(config *TestCardanoChainConfig) ApexSystemOptions {
	return func(h *ApexSystemConfig) {
		h.VectorConfig = config
	}
}

func WithCardanoConfig(config *TestCardanoChainConfig) ApexSystemOptions {
	return func(h *ApexSystemConfig) {
		h.CardanoConfig = config
	}
}

func WithNexusConfig(config *TestEVMChainConfig) ApexSystemOptions {
	return func(h *ApexSystemConfig) {
		h.NexusConfig = config
	}
}

func WithPolygonConfig(config *TestEVMChainConfig) ApexSystemOptions {
	return func(h *ApexSystemConfig) {
		h.PolygonConfig = config
	}
}

func WithEthereumConfig(config *TestEVMChainConfig) ApexSystemOptions {
	return func(h *ApexSystemConfig) {
		h.EthereumConfig = config
	}
}

func WithKatanaConfig(config *TestEVMChainConfig) ApexSystemOptions {
	return func(h *ApexSystemConfig) {
		h.KatanaConfig = config
	}
}

func WithSeiConfig(config *TestEVMChainConfig) ApexSystemOptions {
	return func(h *ApexSystemConfig) {
		h.SeiConfig = config
	}
}

func WithArbitrumConfig(config *TestEVMChainConfig) ApexSystemOptions {
	return func(h *ApexSystemConfig) {
		h.ArbitrumConfig = config
	}
}

func WithScrollConfig(config *TestEVMChainConfig) ApexSystemOptions {
	return func(h *ApexSystemConfig) {
		h.ScrollConfig = config
	}
}

func WithUnichainConfig(config *TestEVMChainConfig) ApexSystemOptions {
	return func(h *ApexSystemConfig) {
		h.UnichainConfig = config
	}
}

func WithSolanaConfig(config *TestSolanaChainConfig) ApexSystemOptions {
	return func(h *ApexSystemConfig) {
		h.SolanaConfig = config
		h.BladeValidatorCount = 5
	}
}

// WithBitcoinConfig replaces the whole Bitcoin chain config. It overwrites what the other
// WithBitcoin* options set, so pass it first: the options run in the order given.
func WithBitcoinConfig(config *TestBitcoinChainConfig) ApexSystemOptions {
	return func(h *ApexSystemConfig) {
		h.BitcoinConfig = config
	}
}

// bitcoinConfigOf returns the Bitcoin config of h, creating the default (disabled) one when it is
// nil, so that the WithBitcoin* options do not panic on a config built without it.
func bitcoinConfigOf(h *ApexSystemConfig) *TestBitcoinChainConfig {
	if h.BitcoinConfig == nil {
		h.BitcoinConfig = NewBitcoinChainConfig(false)
	}

	return h.BitcoinConfig
}

// WithBitcoinEnabled switches the Bitcoin regtest chain on or off. The other WithBitcoin* options
// change the config it enables; do not pass them before WithBitcoinConfig, which replaces it.
func WithBitcoinEnabled(enabled bool) ApexSystemOptions {
	return func(h *ApexSystemConfig) {
		cfg := bitcoinConfigOf(h)
		cfg.IsEnabled = enabled

		if enabled && cfg.TreasuryAddress == "" {
			cfg.TreasuryAddress, _ = newBitcoinTreasuryAddress(cfg.Network)
		}
	}
}

// WithBitcoinMineInterval sets the interval of the background regtest miner; zero turns the miner
// off and the test mines every block itself.
func WithBitcoinMineInterval(interval time.Duration) ApexSystemOptions {
	return func(h *ApexSystemConfig) {
		bitcoinConfigOf(h).MineInterval = interval
	}
}

// WithBitcoinConfirmationBlockCount sets the number of confirmations the oracle waits for on the
// Bitcoin chain (6 by default; lower it, for example to 2, to speed tests up).
func WithBitcoinConfirmationBlockCount(count uint) ApexSystemOptions {
	return func(h *ApexSystemConfig) {
		bitcoinConfigOf(h).ConfirmationBlockCount = count
	}
}

// WithBitcoinInValidatorComponents is the one switch that puts the Bitcoin chain into the
// validator components: its chain config, the bitcoin directions and tokens, and wBTC on the other
// chains. It is off by default because the validator components cannot bridge Bitcoin before
// AD-1278, see TestBitcoinChainConfig.InValidatorComponents.
func WithBitcoinInValidatorComponents(enabled bool) ApexSystemOptions {
	return func(h *ApexSystemConfig) {
		bitcoinConfigOf(h).InValidatorComponents = enabled
	}
}

func WithCustomConfigHandlers(
	callbackOracle, callbackRelayer, callbackDirections, callbackChainIDs CustomConfigHandler) ApexSystemOptions {
	return func(h *ApexSystemConfig) {
		h.CustomOracleConfigHandler = callbackOracle
		h.CustomRelayerConfigHandler = callbackRelayer
		h.CustomDirectionsConfigHandler = callbackDirections
		h.CustomChainIDsConfigHandler = callbackChainIDs
	}
}

func WithUserCnt(userCnt uint) ApexSystemOptions {
	return func(h *ApexSystemConfig) {
		h.UserCnt = userCnt
	}
}

func WithBridgingAddrCnt(chainID ChainID, addressCnt int) ApexSystemOptions {
	return func(h *ApexSystemConfig) {
		h.UpdateAddressCountChains = append(h.UpdateAddressCountChains, chainID)

		switch chainID {
		case ChainIDPrime:
			h.PrimeConfig.BridgingAddressCnt = addressCnt
		case ChainIDVector:
			h.VectorConfig.BridgingAddressCnt = addressCnt
		case ChainIDCardano:
			h.CardanoConfig.BridgingAddressCnt = addressCnt
		}
	}
}

func getDefaultApexSystemConfig() *ApexSystemConfig {
	return &ApexSystemConfig{
		APIValidatorID: 1,
		APIPortStart:   40000,
		APIKey:         "test_api_key",

		BladeValidatorCount: 4,

		PrimeConfig:    NewPrimeChainConfig(),
		VectorConfig:   NewVectorChainConfig(),
		CardanoConfig:  NewCardanoChainConfig(false),
		NexusConfig:    NewNexusChainConfig(false),
		PolygonConfig:  NewPolygonChainConfig(false),
		EthereumConfig: NewEthereumChainConfig(false),
		KatanaConfig:   NewKatanaChainConfig(false),
		SeiConfig:      NewSeiChainConfig(false),
		ArbitrumConfig: NewArbitrumChainConfig(false),
		ScrollConfig:   NewScrollChainConfig(false),
		UnichainConfig: NewUnichainChainConfig(false),
		SolanaConfig:   NewSolanaChainConfig(false),
		BitcoinConfig:  NewBitcoinChainConfig(false),

		UserCnt: 10,
	}
}

func getDefaultSkylineSystemConfig() *ApexSystemConfig {
	return &ApexSystemConfig{
		APIValidatorID: 1,
		APIPortStart:   40000,
		APIKey:         "test_api_key",

		BladeValidatorCount: 4,

		PrimeConfig:    NewPrimeChainConfig(),
		VectorConfig:   NewVectorChainConfig(),
		CardanoConfig:  NewCardanoChainConfig(true),
		NexusConfig:    NewNexusChainConfig(false),
		PolygonConfig:  NewPolygonChainConfig(false),
		EthereumConfig: NewEthereumChainConfig(false),
		KatanaConfig:   NewKatanaChainConfig(false),
		SeiConfig:      NewSeiChainConfig(false),
		ArbitrumConfig: NewArbitrumChainConfig(false),
		ScrollConfig:   NewScrollChainConfig(false),
		UnichainConfig: NewUnichainChainConfig(false),
		SolanaConfig:   NewSolanaChainConfig(false),
		BitcoinConfig:  NewBitcoinChainConfig(false),

		UserCnt: 10,
	}
}

func (asc *ApexSystemConfig) ServiceCount() int {
	// Prime
	count := 1

	if asc.VectorConfig.IsEnabled {
		count++
	}

	if asc.CardanoConfig.IsEnabled {
		count++
	}

	if asc.NexusConfig.IsEnabled {
		count++
	}

	if asc.PolygonConfig.IsEnabled {
		count++
	}

	if asc.EthereumConfig.IsEnabled {
		count++
	}

	if asc.KatanaConfig.IsEnabled {
		count++
	}

	if asc.SeiConfig.IsEnabled {
		count++
	}

	if asc.ArbitrumConfig.IsEnabled {
		count++
	}

	if asc.ScrollConfig.IsEnabled {
		count++
	}

	if asc.UnichainConfig.IsEnabled {
		count++
	}

	if asc.SolanaConfig.IsEnabled {
		count++
	}

	if asc.BitcoinConfig != nil && asc.BitcoinConfig.IsEnabled {
		count++
	}

	return count
}

func (asc *ApexSystemConfig) applyPremineFundingOptions(users []*TestApexUser) {
	if len(asc.PrimeConfig.PreminesAddresses) == 0 {
		asc.PrimeConfig.PreminesAddresses = make([]string, 0, len(users))
	}

	if len(asc.VectorConfig.PreminesAddresses) == 0 {
		asc.VectorConfig.PreminesAddresses = make([]string, 0, len(users))
	}

	if len(asc.CardanoConfig.PreminesAddresses) == 0 {
		asc.CardanoConfig.PreminesAddresses = make([]string, 0, len(users))
	}

	if len(asc.NexusConfig.PreminesAddresses) == 0 {
		asc.NexusConfig.PreminesAddresses = make([]types.Address, 0, len(users))
	}

	if len(asc.PolygonConfig.PreminesAddresses) == 0 {
		asc.PolygonConfig.PreminesAddresses = make([]types.Address, 0, len(users))
	}

	if len(asc.EthereumConfig.PreminesAddresses) == 0 {
		asc.EthereumConfig.PreminesAddresses = make([]types.Address, 0, len(users))
	}

	if len(asc.KatanaConfig.PreminesAddresses) == 0 {
		asc.KatanaConfig.PreminesAddresses = make([]types.Address, 0, len(users))
	}

	if len(asc.SeiConfig.PreminesAddresses) == 0 {
		asc.SeiConfig.PreminesAddresses = make([]types.Address, 0, len(users))
	}

	if len(asc.ArbitrumConfig.PreminesAddresses) == 0 {
		asc.ArbitrumConfig.PreminesAddresses = make([]types.Address, 0, len(users))
	}

	if len(asc.ScrollConfig.PreminesAddresses) == 0 {
		asc.ScrollConfig.PreminesAddresses = make([]types.Address, 0, len(users))
	}

	if len(asc.UnichainConfig.PreminesAddresses) == 0 {
		asc.UnichainConfig.PreminesAddresses = make([]types.Address, 0, len(users))
	}

	if len(asc.SolanaConfig.PreminesAddresses) == 0 {
		asc.SolanaConfig.PreminesAddresses = make([]string, 0, len(users))
	}

	if asc.BitcoinConfig != nil && len(asc.BitcoinConfig.PreminesAddresses) == 0 {
		asc.BitcoinConfig.PreminesAddresses = make([]string, 0, len(users))
	}

	for _, user := range users {
		asc.PrimeConfig.PreminesAddresses = append(asc.PrimeConfig.PreminesAddresses,
			hex.EncodeToString(user.PrimeAddress.GetBytes()))

		if user.HasVectorWallet {
			asc.VectorConfig.PreminesAddresses = append(asc.VectorConfig.PreminesAddresses,
				hex.EncodeToString(user.VectorAddress.GetBytes()))
		}

		if user.HasCardanoWallet {
			asc.CardanoConfig.PreminesAddresses = append(asc.CardanoConfig.PreminesAddresses,
				hex.EncodeToString(user.CardanoAddress.GetBytes()))
		}

		if user.HasNexusWallet {
			asc.NexusConfig.PreminesAddresses = append(asc.NexusConfig.PreminesAddresses, user.NexusAddress)
		}

		if user.HasPolygonWallet {
			asc.PolygonConfig.PreminesAddresses = append(asc.PolygonConfig.PreminesAddresses, user.PolygonAddress)
		}

		if user.HasEthereumWallet {
			asc.EthereumConfig.PreminesAddresses = append(asc.EthereumConfig.PreminesAddresses, user.EthereumAddress)
		}

		if user.HasKatanaWallet {
			asc.KatanaConfig.PreminesAddresses = append(asc.KatanaConfig.PreminesAddresses, user.KatanaAddress)
		}

		if user.HasSeiWallet {
			asc.SeiConfig.PreminesAddresses = append(asc.SeiConfig.PreminesAddresses, user.SeiAddress)
		}

		if user.HasArbitrumWallet {
			asc.ArbitrumConfig.PreminesAddresses = append(asc.ArbitrumConfig.PreminesAddresses, user.ArbitrumAddress)
		}

		if user.HasScrollWallet {
			asc.ScrollConfig.PreminesAddresses = append(asc.ScrollConfig.PreminesAddresses, user.ScrollAddress)
		}

		if user.HasUnichainWallet {
			asc.UnichainConfig.PreminesAddresses = append(asc.UnichainConfig.PreminesAddresses, user.UnichainAddress)
		}

		if user.HasSolanaWallet {
			asc.SolanaConfig.PreminesAddresses = append(asc.SolanaConfig.PreminesAddresses, user.SolanaAddress)
		}

		if user.HasBitcoinWallet && asc.BitcoinConfig != nil {
			asc.BitcoinConfig.PreminesAddresses = append(asc.BitcoinConfig.PreminesAddresses, user.BitcoinAddress)
		}
	}
}

func (asc *ApexSystemConfig) GetTelemetryForValidatorIdx(idx int) string {
	switch asc.TelemetryConfig {
	case PrometheusTelemetry:
		return fmt.Sprintf("0.0.0.0:%d", 5001+idx)
	case PrometheusAndDataDogTelemetry:
		return fmt.Sprintf("0.0.0.0:%d,localhost:%d", 5001+idx, 8126+idx)
	default:
		return ""
	}
}

func IsCardanoTypeChain(chainID ChainID) bool {
	return chainID == ChainIDCardano || chainID == ChainIDPrime || chainID == ChainIDVector
}

// addWrappedBitcoin makes wBTC mintable on the other enabled chains. It does something only when
// Bitcoin is in the validator components (AD-1278); otherwise no chain mints wBTC and the other
// chains stay as they are.
//
// With the switch on it also sets CustodialAddressGeneration and FundRelayerAmount on every
// enabled Cardano chain, because minting wBTC on a Cardano chain needs a custodial address and a
// funded relayer there. These two settings overwrite what the test configured on those chains.
func (asc *ApexSystemConfig) addWrappedBitcoin() {
	if asc.BitcoinConfig == nil || !asc.BitcoinConfig.IsEnabled || !asc.BitcoinConfig.InValidatorComponents {
		return
	}

	for _, config := range []*TestCardanoChainConfig{asc.PrimeConfig, asc.VectorConfig, asc.CardanoConfig} {
		if config == nil || !config.IsEnabled {
			continue
		}

		if config.MintableTokens == nil {
			config.MintableTokens = map[uint16]string{}
		}

		config.MintableTokens[WBTCTokenID] = WBTCTokenName
		config.CustodialAddressGeneration = true
		config.FundRelayerAmount = WeiToDfm(defaultFundTokenAmount).Uint64()
	}

	for _, config := range []*TestEVMChainConfig{
		asc.NexusConfig, asc.PolygonConfig, asc.EthereumConfig, asc.KatanaConfig,
		asc.SeiConfig, asc.ArbitrumConfig, asc.ScrollConfig, asc.UnichainConfig,
	} {
		if config != nil && config.IsEnabled {
			config.MintTokens = append(config.MintTokens,
				EVMTokenInfo{ID: WBTCTokenID, Name: WBTCTokenName, Symbol: WBTCTokenName})
		}
	}

	if asc.SolanaConfig != nil && asc.SolanaConfig.IsEnabled {
		if asc.SolanaConfig.MintableTokens == nil {
			asc.SolanaConfig.MintableTokens = map[uint16]string{}
		}

		asc.SolanaConfig.MintableTokens[WBTCTokenID] = WBTCTokenName
	}
}
