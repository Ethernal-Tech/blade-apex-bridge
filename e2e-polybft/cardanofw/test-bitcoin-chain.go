package cardanofw

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"math/big"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/0xPolygon/polygon-edge/consensus/polybft/contractsapi"
	"github.com/0xPolygon/polygon-edge/contracts"
	"github.com/0xPolygon/polygon-edge/crypto"
	"github.com/0xPolygon/polygon-edge/e2e-polybft/btcfw"
	"github.com/0xPolygon/polygon-edge/e2e-polybft/e2eindexer"
	"github.com/0xPolygon/polygon-edge/txrelayer"
	"github.com/0xPolygon/polygon-edge/types"
	btccommon "github.com/Ethernal-Tech/bitcoin-infrastructure/common"
	btcprovider "github.com/Ethernal-Tech/bitcoin-infrastructure/provider"
	btcsendtx "github.com/Ethernal-Tech/bitcoin-infrastructure/sendtx"
	carsendtx "github.com/Ethernal-Tech/cardano-infrastructure/sendtx"
	carwallet "github.com/Ethernal-Tech/cardano-infrastructure/wallet"
	solanawallet "github.com/Ethernal-Tech/solana-infrastructure/wallet"
	"github.com/btcsuite/btcd/psbt/v2"
	"github.com/btcsuite/btcd/wire/v2"
)

const (
	// BitcoinMaxTxsPerBatch is the most bridging requests Blade puts in one Bitcoin batch.
	BitcoinMaxTxsPerBatch = 5

	bitcoinBTCNodeAuthEnv = "APEX_E2E_BTC_NODE_AUTH"

	defaultBitcoinPremineSats        = int64(100_000_000) // 1 BTC per user
	defaultBitcoinAdminFundSats      = int64(1_000_000_000)
	defaultBitcoinRelayerFundSats    = int64(10_000_000)
	defaultBitcoinFeeAddrFundSats    = int64(100_000_000)
	defaultBitcoinFundSats           = int64(10_000_000) // 0.1 BTC in the bridging address
	defaultBitcoinMaxFeeRateKvB      = int64(100_000)    // 100 sat/vB
	defaultBitcoinMaxBoostFeeSats    = int64(100_000)
	defaultBitcoinMaxAmountSats      = uint64(100_000_000) // 1 BTC per transfer
	defaultBitcoinConfirmationBlocks = uint(2)
	defaultBitcoinFeeRateSatPerVB    = 2 // fixed, a fresh regtest chain has no fee estimate

	rawPaymentFeeRateFactor = 5

	// the bridge contract getter that returns the keys every validator registered for a chain
	getValidatorsChainDataMethod = "getValidatorsChainData"
)

// ErrBitcoinNotSupportedUntilValidatorComponents is returned by what only works once the validator
// components handle Bitcoin (AD-1278) and the test did not switch that on.
var ErrBitcoinNotSupportedUntilValidatorComponents = errors.New(
	"not supported until AD-1278: the validator components cannot bridge Bitcoin yet " +
		"(enable with WithBitcoinInValidatorComponents)")

// errBitcoinNodeNotRunning is returned by what needs the regtest node before RunChain started it.
var errBitcoinNodeNotRunning = errors.New(
	"the bitcoin regtest node is not running: RunChain failed or did not run, see its error above")

// weiPerSat is 10^10: one satoshi in wei.
var weiPerSat = big.NewInt(10_000_000_000)

// weiToSatExact converts an amount in wei to satoshis. Unlike WeiToSat it does not round: it
// rejects nil, negative, and amounts that are not a multiple of 10^10 wei or do not fit a uint64,
// because a silent round-down would send another amount than the test asked for.
func weiToSatExact(wei *big.Int) (uint64, error) {
	if wei == nil {
		return 0, errors.New("amount is nil")
	}

	if wei.Sign() < 0 {
		return 0, fmt.Errorf("amount %s is negative", wei)
	}

	sat, rem := new(big.Int).QuoRem(wei, weiPerSat, new(big.Int))
	if rem.Sign() != 0 {
		return 0, fmt.Errorf("amount %s wei is not a whole number of satoshis (a multiple of 10^10 wei)", wei)
	}

	if !sat.IsUint64() || sat.Uint64() > math.MaxInt64 {
		return 0, fmt.Errorf("amount %s wei is too large for bitcoin", wei)
	}

	return sat.Uint64(), nil
}

// TestBitcoinChainConfig configures the local Bitcoin regtest chain of the e2e system.
//
// Amounts named ...Sats are in satoshis. The amounts that go to the bridge (MinBridgingFee,
// MinOperationFee, FeeAddrBridging, InitialHotWalletAmount) are in wei like on every other chain:
// 1 BTC = 10^8 satoshis = 10^18 wei, see SatToWei.
type TestBitcoinChainConfig struct {
	ChainID   string
	IsEnabled bool

	// InValidatorComponents is the single switch that puts Bitcoin into the validator components:
	// the chain config for the oracle, batcher and relayer (generate-configs bitcoin-chain), the
	// bitcoin directions and tokens in the directions config, wBTC on the other chains and the
	// funding of the fee and relayer addresses.
	//
	// It is off because the validator components on apex-bridge feat/btc-integration cannot bridge
	// Bitcoin before AD-1278 wires the Bitcoin oracle, batcher and relayer in. With the switch off
	// the Bitcoin chain still runs next to the system, its validators' keys are registered on
	// Blade and the bridging and fee addresses are derived, but no validator component sees it.
	InValidatorComponents bool

	Network btccommon.Network

	// MineInterval is the interval of the background miner; zero means the test mines by hand.
	MineInterval time.Duration
	// ConfirmationBlockCount is the number of confirmations the oracle waits for. Lower it (for
	// example to 2) to speed tests up; the production value is 6.
	ConfirmationBlockCount uint

	PreminesAddresses []string
	PremineSats       int64
	AdminFundSats     int64
	RelayerFundSats   int64
	FeeAddrFundSats   int64

	// FundAmount is what FundWallets sends from the admin to the bridging address as a hot wallet
	// increment when Bitcoin is in the validator components, like FundAmount of the other chains.
	// It is the liquidity of the bridge on Bitcoin: a batch toward Bitcoin also moves
	// FeeAddrBridging of every request from the bridging address to the fee address, so BTC that
	// was only deposited and then bridged back is not enough. Zero or nil sends nothing.
	FundAmount             *big.Int // in wei
	InitialHotWalletAmount *big.Int // in wei
	MinBridgingFee         *big.Int // in wei
	MinBridgingAmount      *big.Int // in wei
	MinOperationFee        *big.Int // in wei
	FeeAddrBridging        *big.Int // in wei
	CurrencyID             uint16

	TreasuryAddress string

	// the caps of the batcher and the relayer's boost, passed to generate-configs
	MaxFeeRateSatPerKvB int64
	MaxBoostFeeSats     int64

	// MaxAmountAllowedToBridgeSats is the per-transfer cap of the chain in satoshis, passed to
	// generate-configs: the oracle refuses a deposit that pays more and a payout above it.
	MaxAmountAllowedToBridgeSats uint64

	// DepositFeeRate is the fee rate in sat/vB of the deposits the framework builds. A fresh
	// regtest chain has no fee estimate, so a rate must be given.
	DepositFeeRate float64

	// ExtraNodeArgs are added to the bitcoind command line.
	ExtraNodeArgs []string
}

// NewBitcoinChainConfig returns the default configuration of the Bitcoin regtest chain.
func NewBitcoinChainConfig(enabled bool) *TestBitcoinChainConfig {
	// a treasury key is generated only for the chain that runs; NewTestBitcoinChain reports a
	// failure to generate it
	treasury := ""
	if enabled {
		treasury, _ = newBitcoinTreasuryAddress(btccommon.NetworkRegtest)
	}

	return &TestBitcoinChainConfig{
		ChainID:                ChainIDBitcoin,
		IsEnabled:              enabled,
		Network:                btccommon.NetworkRegtest,
		MineInterval:           btcfw.DefaultMineInterval,
		ConfirmationBlockCount: defaultBitcoinConfirmationBlocks,
		PremineSats:            defaultBitcoinPremineSats,
		AdminFundSats:          defaultBitcoinAdminFundSats,
		RelayerFundSats:        defaultBitcoinRelayerFundSats,
		FeeAddrFundSats:        defaultBitcoinFeeAddrFundSats,
		FundAmount:             SatToWei(big.NewInt(defaultBitcoinFundSats)),
		InitialHotWalletAmount: big.NewInt(0),
		MinBridgingFee:         SatToWei(big.NewInt(1_000)),
		MinBridgingAmount:      SatToWei(big.NewInt(1_000)),
		MinOperationFee:        big.NewInt(0),
		FeeAddrBridging:        SatToWei(big.NewInt(10_000)),
		CurrencyID:             BTCTokenID,
		TreasuryAddress:        treasury,
		MaxFeeRateSatPerKvB:    defaultBitcoinMaxFeeRateKvB,
		MaxBoostFeeSats:        defaultBitcoinMaxBoostFeeSats,

		MaxAmountAllowedToBridgeSats: defaultBitcoinMaxAmountSats,
		DepositFeeRate:               defaultBitcoinFeeRateSatPerVB,
	}
}

// newBitcoinTreasuryAddress returns a valid address of the network whose key nobody keeps: the
// treasury only has to be a valid address for generate-configs.
func newBitcoinTreasuryAddress(network btccommon.Network) (string, error) {
	treasury, err := btcfw.NewWallet(network)
	if err != nil {
		return "", fmt.Errorf("treasury address: %w", err)
	}

	return treasury.Address(), nil
}

// TestBitcoinChain is a Bitcoin regtest chain next to the Skyline system.
type TestBitcoinChain struct {
	config  *TestBitcoinChainConfig
	node    *btcfw.Node
	admin   *btcfw.Wallet
	indexer e2eindexer.TxsExecutedComponent

	mu            sync.Mutex
	validatorKeys map[int]btcfw.ValidatorKeys
	relayerAddr   string

	bridgeURL      string
	chainIDsConfig string
	scripts        *btcfw.BridgeScripts
	bridgeAddr     string
	feeAddr        string
}

var _ ITestApexChain = (*TestBitcoinChain)(nil)

// NewTestBitcoinChain returns the Bitcoin chain, or a dummy chain when Bitcoin is disabled.
func NewTestBitcoinChain(config *TestBitcoinChainConfig) (ITestApexChain, error) {
	if config == nil || !config.IsEnabled {
		return NewTestApexChainDummy(nil), nil
	}

	// the framework signs with BIP86 keys it generates and funds them from a regtest node, so it
	// refuses any other network instead of building mainnet or testnet addresses
	if config.Network != btccommon.NetworkRegtest {
		return nil, fmt.Errorf("bitcoin network %q is not supported: the e2e framework runs regtest only",
			config.Network)
	}

	if config.TreasuryAddress == "" {
		treasury, err := newBitcoinTreasuryAddress(config.Network)
		if err != nil {
			return nil, err
		}

		config.TreasuryAddress = treasury
	}

	admin, err := btcfw.NewWallet(config.Network)
	if err != nil {
		return nil, err
	}

	return &TestBitcoinChain{
		config:        config,
		admin:         admin,
		indexer:       e2eindexer.NewTxsExecutedComponentDummy(),
		validatorKeys: map[int]btcfw.ValidatorKeys{},
	}, nil
}

// Node returns the regtest node. It is nil before RunChain.
func (bc *TestBitcoinChain) Node() *btcfw.Node {
	return bc.node
}

// Config returns the configuration of the chain.
func (bc *TestBitcoinChain) Config() *TestBitcoinChainConfig {
	return bc.config
}

// BridgingAddress returns the bridging address, set by CreateAddresses.
func (bc *TestBitcoinChain) BridgingAddress() string {
	return bc.bridgeAddr
}

// FeeAddress returns the fee address, set by CreateAddresses.
func (bc *TestBitcoinChain) FeeAddress() string {
	return bc.feeAddr
}

// BridgeScripts returns the bridging and the fee script, set by CreateAddresses.
func (bc *TestBitcoinChain) BridgeScripts() *btcfw.BridgeScripts {
	return bc.scripts
}

// LocalValidatorKeys returns the Bitcoin keys every validator created locally with wallet-create,
// by validator ID.
func (bc *TestBitcoinChain) LocalValidatorKeys() map[int]btcfw.ValidatorKeys {
	bc.mu.Lock()
	defer bc.mu.Unlock()

	keys := make(map[int]btcfw.ValidatorKeys, len(bc.validatorKeys))
	for id, k := range bc.validatorKeys {
		keys[id] = k
	}

	return keys
}

// RegisteredValidatorKeys reads the Bitcoin keys of every validator stored on Blade, in the order
// of the contract.
func (bc *TestBitcoinChain) RegisteredValidatorKeys(bridgeURL string) ([]btcfw.ValidatorKeys, error) {
	txRelayer, err := txrelayer.NewTxRelayer(txrelayer.WithIPAddress(bridgeURL))
	if err != nil {
		return nil, err
	}

	method := contractsapi.ApexBridgeContracts.Bridge.Abi.GetMethod(getValidatorsChainDataMethod)
	if method == nil {
		return nil, fmt.Errorf("bridge contract has no %s method", getValidatorsChainDataMethod)
	}

	input, err := method.Encode([]any{ChainIDToInt(ChainIDBitcoin)})
	if err != nil {
		return nil, err
	}

	response, err := txRelayer.Call(types.ZeroAddress, contracts.Bridge, input)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", getValidatorsChainDataMethod, err)
	}

	raw, err := hex.DecodeString(trim0x(response))
	if err != nil {
		return nil, err
	}

	decoded, err := method.Outputs.Decode(raw)
	if err != nil {
		return nil, err
	}

	return decodeBitcoinValidatorKeys(decoded)
}

func decodeBitcoinValidatorKeys(decoded any) ([]btcfw.ValidatorKeys, error) {
	out, ok := decoded.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("unexpected output type %T", decoded)
	}

	var items []map[string]any

	for _, v := range out { // a single, unnamed output
		items, ok = v.([]map[string]any)
		if !ok {
			return nil, fmt.Errorf("unexpected validators chain data type %T", v)
		}
	}

	keys := make([]btcfw.ValidatorKeys, 0, len(items))

	for i, item := range items {
		slots, ok := item["key"].([4]*big.Int)
		if !ok {
			return nil, fmt.Errorf("validator %d: unexpected key type %T", i, item["key"])
		}

		k, err := btcfw.ValidatorKeysFromChainData(slots)
		if err != nil {
			return nil, fmt.Errorf("validator %d: %w", i, err)
		}

		keys = append(keys, k)
	}

	return keys, nil
}

// RunChain starts bitcoind -regtest on a free port, mines the coinbase maturity blocks and starts
// the miner. The node and its data directory are removed when the test ends.
func (bc *TestBitcoinChain) RunChain(t *testing.T) error {
	t.Helper()

	node, err := btcfw.StartNode(t, btcfw.NodeConfig{
		MineInterval: bc.config.MineInterval,
		ExtraArgs:    bc.config.ExtraNodeArgs,
	})
	if err != nil {
		return err
	}

	bc.node = node

	fmt.Printf("%s chain setup done: rpc = %s, datadir = %s\n", bc.config.ChainID, node.RPCURL(), node.DataDir())

	return nil
}

// Stop stops the miner and bitcoind.
func (bc *TestBitcoinChain) Stop() error {
	if bc.node == nil {
		return nil
	}

	return bc.node.Stop()
}

// CreateWallets creates the Bitcoin batcher keys of the validator (and the relayer key for the
// validator that runs the relayer).
func (bc *TestBitcoinChain) CreateWallets(validator *TestApexValidator) error {
	keys, err := validator.BitcoinWalletCreate(bc.ChainID())
	if err != nil {
		return err
	}

	bc.mu.Lock()
	bc.validatorKeys[validator.ID] = keys
	bc.mu.Unlock()

	if RunRelayerOnValidatorID == validator.ID {
		relayerAddr, err := validator.RelayerWalletCreate(bc.ChainID())
		if err != nil {
			return err
		}

		bc.mu.Lock()
		bc.relayerAddr = relayerAddr
		bc.mu.Unlock()
	}

	return nil
}

// CreateAddresses reads the keys of every validator from Blade and derives the bridging and the
// fee address from them, the way the batcher does.
func (bc *TestBitcoinChain) CreateAddresses(_ *crypto.ECDSAKey, bridgeURL, chainIDsConfig string) error {
	bc.bridgeURL = bridgeURL
	bc.chainIDsConfig = chainIDsConfig

	keys, err := bc.RegisteredValidatorKeys(bridgeURL)
	if err != nil {
		return fmt.Errorf("read validators bitcoin keys: %w", err)
	}

	scripts, err := btcfw.DeriveBridgeScripts(keys)
	if err != nil {
		return err
	}

	bridgeAddr, feeAddr, err := scripts.Addresses(bc.config.Network)
	if err != nil {
		return err
	}

	bc.scripts, bc.bridgeAddr, bc.feeAddr = scripts, bridgeAddr, feeAddr

	return nil
}

// FundWallets funds the premine addresses of the users and the admin on regtest. When Bitcoin is
// in the validator components it also funds the fee address and the relayer address.
func (bc *TestBitcoinChain) FundWallets(ctx context.Context) error {
	if bc.node == nil {
		return errBitcoinNodeNotRunning
	}

	fund := func(addr string, sats int64) error {
		if addr == "" || sats <= 0 {
			return nil
		}

		_, err := bc.node.Fund(ctx, addr, sats)

		return err
	}

	if err := fund(bc.admin.Address(), bc.config.AdminFundSats); err != nil {
		return fmt.Errorf("fund admin: %w", err)
	}

	for _, addr := range bc.config.PreminesAddresses {
		if err := fund(addr, bc.config.PremineSats); err != nil {
			return fmt.Errorf("fund premine %s: %w", addr, err)
		}
	}

	if !bc.config.InValidatorComponents {
		return nil
	}

	if err := fund(bc.feeAddr, bc.config.FeeAddrFundSats); err != nil {
		return fmt.Errorf("fund fee address: %w", err)
	}

	if err := fund(bc.relayerAddr, bc.config.RelayerFundSats); err != nil {
		return fmt.Errorf("fund relayer: %w", err)
	}

	// the bridging address is funded like the multisig, gateway or program of the other chains;
	// the indexer starts at genesis (no anchor), so the oracle sees this increment once it starts
	if bc.config.FundAmount != nil && bc.config.FundAmount.Sign() > 0 {
		txid, err := bc.FundHotWallet(ctx, bc.admin.PrivateKeyHex(), bc.config.FundAmount)
		if err != nil {
			return fmt.Errorf("fund bridging address: %w", err)
		}

		if err := bc.node.ConfirmTx(ctx, txid); err != nil {
			return fmt.Errorf("confirm bridging address funding: %w", err)
		}
	}

	return nil
}

// RegisterChain registers the validator's Bitcoin keys on Blade with register-chain --type 3.
func (bc *TestBitcoinChain) RegisterChain(validator *TestApexValidator) error {
	return validator.RegisterChain(
		bc.ChainID(), new(big.Int).Set(bc.config.InitialHotWalletAmount), big.NewInt(0), ChainTypeBitcoin)
}

// InitContracts does nothing: Bitcoin needs no contract on the chain itself.
func (bc *TestBitcoinChain) InitContracts(_ context.Context, _ *crypto.ECDSAKey, _, _ string) error {
	return nil
}

// GenerateChainConfigs writes the Bitcoin chain into the validator components and relayer configs
// of the validator, with generate-configs bitcoin-chain. It does so only when the Bitcoin chain is in the
// validator components (InValidatorComponents); until AD-1278 the validator components do not
// get a Bitcoin chain.
func (bc *TestBitcoinChain) GenerateChainConfigs(_ int, validator *TestApexValidator) error {
	if !bc.config.InValidatorComponents {
		return nil
	}

	if bc.node == nil {
		return errBitcoinNodeNotRunning
	}

	minBridgingFee, err := weiToSatExact(bc.config.MinBridgingFee)
	if err != nil {
		return fmt.Errorf("min bridging fee: %w", err)
	}

	feeAddrBridging, err := weiToSatExact(bc.config.FeeAddrBridging)
	if err != nil {
		return fmt.Errorf("fee address bridging amount: %w", err)
	}

	dbsPath := filepath.Join(validator.dataDirPath, BridgingDBsDir)

	args := []string{
		generateConfigsCommand, "bitcoin-chain",
		chainIDFlag, bc.ChainID(),
		"--btc-node-url", bc.node.RPCURL(),
		// the credentials are passed through the environment, not the command line
		"--btc-node-auth", "env:" + bitcoinBTCNodeAuthEnv,
		"--btc-network", bc.config.Network.String(),
		"--btc-confirmations", strconv.FormatUint(uint64(bc.config.ConfirmationBlockCount), 10),
		"--btc-max-fee-rate", strconv.FormatInt(bc.config.MaxFeeRateSatPerKvB, 10),
		"--btc-max-boost-fee-sats", strconv.FormatInt(bc.config.MaxBoostFeeSats, 10),
		"--btc-max-amount-allowed-to-bridge-sats", strconv.FormatUint(bc.config.MaxAmountAllowedToBridgeSats, 10),
		"--btc-min-fee-for-bridging", strconv.FormatUint(minBridgingFee, 10),
		"--btc-fee-addr-bridging-amount", strconv.FormatUint(feeAddrBridging, 10),
		treasuryAddressFlag, bc.config.TreasuryAddress,
		outputDirFlag, validator.GetBridgingConfigsDir(),
		outputValidatorComponentsFileNameFlag, ValidatorComponentsConfigFileName,
		outputRelayerFileNameFlag, RelayerConfigFileName,
		dbsPathFlag, dbsPath,
		relayerDataDirFlag, validator.GetRelayerDataDir(),
	}

	return RunCommand(ResolveApexBridgeBinary(), args, os.Stdout, bitcoinBTCNodeAuthEnv+"="+bc.node.RPCAuth())
}

// PopulateApexSystem copies the chain info into the system.
func (bc *TestBitcoinChain) PopulateApexSystem(t *testing.T, apexSystem *ApexSystem) error {
	t.Helper()

	if bc.node == nil {
		return errBitcoinNodeNotRunning
	}

	apexSystem.BitcoinInfo.RelayerAddress = bc.relayerAddr
	apexSystem.BitcoinInfo.JSONRPCAddr = bc.node.RPCURL()
	apexSystem.BitcoinInfo.BridgingAddress = bc.bridgeAddr
	apexSystem.BitcoinInfo.FeeAddress = bc.feeAddr

	return nil
}

// UpdateTxSendChainConfiguration does nothing: Bitcoin deposits are built with the Bitcoin sendtx
// library, not with the Cardano one.
func (bc *TestBitcoinChain) UpdateTxSendChainConfiguration(_ map[string]carsendtx.ChainConfig) {}

// DeployMintingContract does nothing: BTC is the locked and unlocked currency of the Bitcoin
// chain, and wBTC is minted on the other chains.
func (bc *TestBitcoinChain) DeployMintingContract(_ context.Context, _ string) error {
	return nil
}

// ChainID returns "bitcoin".
func (bc *TestBitcoinChain) ChainID() string {
	return bc.config.ChainID
}

// GetAddressBalance returns the BTC balance of the address in wei, under the currency key.
func (bc *TestBitcoinChain) GetAddressBalance(ctx context.Context, addr string) (map[string]*big.Int, error) {
	if bc.node == nil {
		return nil, errBitcoinNodeNotRunning
	}

	utxos, err := bc.node.Provider().GetUtxos(ctx, addr)
	if err != nil {
		return nil, err
	}

	return bitcoinBalance(utxos), nil
}

// bitcoinBalance sums the values of the UTXOs (in satoshis) and returns the total in wei under the
// currency key, the way the other chains report their currency.
func bitcoinBalance(utxos []btcprovider.Utxo) map[string]*big.Int {
	total := new(big.Int)
	for _, u := range utxos {
		total.Add(total, big.NewInt(u.Value))
	}

	return map[string]*big.Int{carwallet.AdaTokenName: SatToWei(total)}
}

// GetAddressBalanceWithTokenName returns the BTC balance of the address in wei under tokenName.
// BTC is the only token on Bitcoin, so tokenName must name it: its chain specific name (the
// token name the bridging helpers use) or the currency key of GetAddressBalance.
func (bc *TestBitcoinChain) GetAddressBalanceWithTokenName(
	ctx context.Context, addr string, tokenName string,
) (map[string]*big.Int, error) {
	if tokenName != BitcoinCurrencyChainSpecific && tokenName != carwallet.AdaTokenName {
		return nil, fmt.Errorf("bitcoin has no token %q, BTC is the only token", tokenName)
	}

	balance, err := bc.GetAddressBalance(ctx, addr)
	if err != nil {
		return nil, err
	}

	return map[string]*big.Int{tokenName: balance[carwallet.AdaTokenName]}, nil
}

// bitcoinDeposit is a bridging request translated to what the sendtx library takes: satoshis and
// an encoded receiver.
type bitcoinDeposit struct {
	DstChainID   uint8
	Receiver     btcsendtx.Receiver
	Amount       uint64
	BridgingFee  uint64
	OperationFee uint64
}

// newBitcoinDeposit maps the bridging request to a deposit. The deposit has exactly one receiver.
// The amount and the bridging fee are required; an unset operation fee means none (0), while a set
// one must be a whole number of satoshis.
func newBitcoinDeposit(params BridgingRequestParams) (bitcoinDeposit, error) {
	if len(params.Receivers) != 1 {
		return bitcoinDeposit{}, errors.New("a bitcoin deposit has exactly one receiver")
	}

	// there is exactly one entry, checked above
	var (
		receiverAddr string
		amount       ReceiverAmount
	)

	for receiverAddr, amount = range params.Receivers {
		break
	}

	receiver, err := bitcoinNoteReceiver(params.DestChainID, receiverAddr)
	if err != nil {
		return bitcoinDeposit{}, err
	}

	deposit := bitcoinDeposit{DstChainID: ChainIDToInt(params.DestChainID), Receiver: receiver}

	if deposit.Amount, err = weiToSatExact(amount.Amount); err != nil {
		return bitcoinDeposit{}, fmt.Errorf("amount: %w", err)
	}

	if deposit.BridgingFee, err = weiToSatExact(params.FeeAmount); err != nil {
		return bitcoinDeposit{}, fmt.Errorf("bridging fee: %w", err)
	}

	if params.OperationFee != nil {
		if deposit.OperationFee, err = weiToSatExact(params.OperationFee); err != nil {
			return bitcoinDeposit{}, fmt.Errorf("operation fee: %w", err)
		}
	}

	return deposit, nil
}

// BitcoinDepositOptions changes how SendDeposit builds a deposit. The zero value is the deposit
// BridgingRequest sends.
type BitcoinDepositOptions struct {
	// FeeRate is the fee rate in sat/vB; zero means DepositFeeRate of the chain config.
	FeeRate float64
	// NoRBFSignal makes every input final, so the deposit does not signal BIP125 replaceability:
	// only a node with full RBF replaces it.
	NoRBFSignal bool
}

// BridgingRequest sends a deposit with a SKY note from the sender to the bridging address and
// returns the txid. The deposit has one receiver. It is built with the bitcoin-infrastructure
// sendtx library and broadcast through the node; mining it is left to the miner or the test.
func (bc *TestBitcoinChain) BridgingRequest(params BridgingRequestParams) (string, error) {
	return bc.SendDeposit(params, BitcoinDepositOptions{})
}

// SendDeposit is BridgingRequest with options. It spends confirmed coins only and ignores the
// mempool, so a second deposit of a sender with a single coin conflicts with an unconfirmed first
// one: with a higher fee it replaces it.
func (bc *TestBitcoinChain) SendDeposit(params BridgingRequestParams, opts BitcoinDepositOptions) (string, error) {
	if bc.node == nil {
		return "", errBitcoinNodeNotRunning
	}

	if bc.bridgeAddr == "" {
		return "", errors.New("bitcoin bridging address is not derived yet")
	}

	deposit, err := newBitcoinDeposit(params)
	if err != nil {
		return "", err
	}

	sender, err := btcfw.NewWalletFromHex(params.PrivateKey, bc.config.Network)
	if err != nil {
		return "", err
	}

	ctx := params.Ctx
	if ctx == nil {
		ctx = context.Background()
	}

	feeRate := opts.FeeRate
	if feeRate == 0 {
		feeRate = bc.config.DepositFeeRate
	}

	tx, err := btcsendtx.CreateBridgingTx(ctx, bc.node.Provider(), btcsendtx.BridgingTxDto{
		Network:          bc.config.Network,
		SenderAddr:       sender.Address(),
		SenderTaprootKey: sender.InternalKey(),
		BridgeAddr:       bc.bridgeAddr,
		DstChainID:       deposit.DstChainID,
		Receiver:         deposit.Receiver,
		Amount:           deposit.Amount,
		BridgingFee:      deposit.BridgingFee,
		OperationFee:     deposit.OperationFee,
		FeeRate:          btcprovider.FeeRate(feeRate),
	})
	if err != nil {
		return "", fmt.Errorf("create deposit: %w", err)
	}

	if opts.NoRBFSignal {
		for _, in := range tx.Packet.UnsignedTx.TxIn {
			in.Sequence = wire.MaxTxInSequenceNum
		}
	}

	signed, err := sender.SignPSBT(tx.Packet)
	if err != nil {
		return "", err
	}

	txid, err := bc.node.Provider().Broadcast(ctx, signed)
	if err != nil {
		return "", fmt.Errorf("broadcast deposit: %w", err)
	}

	return txid.String(), nil
}

// SendRawPayment pays each receiver from the key's address, in order, and adds a zero value output
// for each of the scripts. Unlike BridgingRequest and SendTx it checks nothing, so it builds the
// payments the bridge must refuse. It returns the transaction, whose outputs to the sender are the
// change.
func (bc *TestBitcoinChain) SendRawPayment(
	ctx context.Context, privateKey string, receivers []btcsendtx.SendReceiver, scripts ...[]byte,
) (*wire.MsgTx, error) {
	if bc.node == nil {
		return nil, errBitcoinNodeNotRunning
	}

	sender, err := btcfw.NewWalletFromHex(privateKey, bc.config.Network)
	if err != nil {
		return nil, err
	}

	tx, err := btcsendtx.CreateSendTx(ctx, bc.node.Provider(), btcsendtx.SendTxDto{
		Network:          bc.config.Network,
		SenderAddr:       sender.Address(),
		SenderTaprootKey: sender.InternalKey(),
		Receivers:        receivers,
		// the fee is worked out before the scripts are added, so it must leave room for them
		FeeRate: btcprovider.FeeRate(rawPaymentFeeRateFactor * bc.config.DepositFeeRate),
	})
	if err != nil {
		return nil, fmt.Errorf("create payment: %w", err)
	}

	for _, script := range scripts {
		tx.Packet.UnsignedTx.AddTxOut(wire.NewTxOut(0, script))
		tx.Packet.Outputs = append(tx.Packet.Outputs, psbt.POutput{})
	}

	signed, err := sender.SignPSBT(tx.Packet)
	if err != nil {
		return nil, err
	}

	if _, err := bc.node.Provider().Broadcast(ctx, signed); err != nil {
		return nil, fmt.Errorf("broadcast payment: %w", err)
	}

	return signed, nil
}

// FundHotWallet sends weiAmount from the key's address to the bridging address as a hot wallet
// increment and returns the txid. On Bitcoin that is a deposit with a fund note, as the
// apex-bridge bitcoin hot-wallet-increment command sends it: the oracle refunds a plain transfer
// to the bridging address (no SKY note), so SendTx cannot fund the hot wallet. The note carries
// no fees and its receiver is not used.
func (bc *TestBitcoinChain) FundHotWallet(ctx context.Context, privateKey string, weiAmount *big.Int) (string, error) {
	if bc.node == nil {
		return "", errBitcoinNodeNotRunning
	}

	if bc.bridgeAddr == "" {
		return "", errors.New("bitcoin bridging address is not derived yet")
	}

	amount, err := weiToSatExact(weiAmount)
	if err != nil {
		return "", fmt.Errorf("amount: %w", err)
	}

	sender, err := btcfw.NewWalletFromHex(privateKey, bc.config.Network)
	if err != nil {
		return "", err
	}

	tx, err := btcsendtx.CreateFundTx(ctx, bc.node.Provider(), btcsendtx.BridgingTxDto{
		Network:          bc.config.Network,
		SenderAddr:       sender.Address(),
		SenderTaprootKey: sender.InternalKey(),
		BridgeAddr:       bc.bridgeAddr,
		DstChainID:       ChainIDToInt(bc.ChainID()),
		Receiver:         btcsendtx.Receiver{Encoding: btcsendtx.EncodingEVM, Bytes: make([]byte, 20)},
		Amount:           amount,
		FeeRate:          btcprovider.FeeRate(bc.config.DepositFeeRate),
	})
	if err != nil {
		return "", fmt.Errorf("create fund deposit: %w", err)
	}

	signed, err := sender.SignPSBT(tx.Packet)
	if err != nil {
		return "", err
	}

	txid, err := bc.node.Provider().Broadcast(ctx, signed)
	if err != nil {
		return "", fmt.Errorf("broadcast fund deposit: %w", err)
	}

	return txid.String(), nil
}

// bitcoinNoteReceiver encodes the receiver address for the SKY note by the type of the destination.
func bitcoinNoteReceiver(dstChain ChainID, addr string) (btcsendtx.Receiver, error) {
	switch {
	case IsCardanoChain(dstChain):
		cardanoAddr, err := carwallet.NewCardanoAddressFromString(addr)
		if err != nil {
			return btcsendtx.Receiver{}, err
		}

		return btcsendtx.Receiver{Encoding: btcsendtx.EncodingCardano, Bytes: cardanoAddr.GetBytes()}, nil
	case IsEVMChain(dstChain):
		raw, err := hex.DecodeString(trim0x(addr))
		if err != nil {
			return btcsendtx.Receiver{}, err
		}

		return btcsendtx.Receiver{Encoding: btcsendtx.EncodingEVM, Bytes: raw}, nil
	case dstChain == ChainIDSolana:
		pub, err := solanawallet.PublicKeyFromAddress(addr)
		if err != nil {
			return btcsendtx.Receiver{}, err
		}

		return btcsendtx.Receiver{Encoding: btcsendtx.EncodingSolana, Bytes: pub.Bytes()}, nil
	default:
		return btcsendtx.Receiver{}, fmt.Errorf("unsupported destination chain %s for a bitcoin deposit", dstChain)
	}
}

// bitcoinPayees converts the receivers of a plain transfer (amounts in wei) to sendtx receivers
// (satoshis). Bitcoin has no native tokens, so a receiver with tokens is an error.
func bitcoinPayees(receivers []GenericTxReceiver) ([]btcsendtx.SendReceiver, error) {
	if len(receivers) == 0 {
		return nil, errors.New("no receivers")
	}

	payees := make([]btcsendtx.SendReceiver, 0, len(receivers))

	for i, r := range receivers {
		if len(r.NativeTokens) > 0 {
			return nil, fmt.Errorf("receiver %d: bitcoin has no native tokens", i)
		}

		sats, err := weiToSatExact(r.Amount)
		if err != nil {
			return nil, fmt.Errorf("receiver %d: %w", i, err)
		}

		payees = append(payees, btcsendtx.SendReceiver{Addr: r.Addr, Amount: sats})
	}

	return payees, nil
}

// SendTx sends a plain transfer from the key's address to the receivers. The metadata, when it is
// not empty, goes into an OP_RETURN output. The amounts are in wei.
func (bc *TestBitcoinChain) SendTx(
	ctx context.Context, privateKey string, metadata []byte, receivers []GenericTxReceiver, _ uint64,
) (string, error) {
	if bc.node == nil {
		return "", errBitcoinNodeNotRunning
	}

	payees, err := bitcoinPayees(receivers)
	if err != nil {
		return "", err
	}

	sender, err := btcfw.NewWalletFromHex(privateKey, bc.config.Network)
	if err != nil {
		return "", err
	}

	tx, err := btcsendtx.CreateSendTx(ctx, bc.node.Provider(), btcsendtx.SendTxDto{
		Network:          bc.config.Network,
		SenderAddr:       sender.Address(),
		SenderTaprootKey: sender.InternalKey(),
		Receivers:        payees,
		Data:             metadata,
		FeeRate:          btcprovider.FeeRate(bc.config.DepositFeeRate),
	})
	if err != nil {
		return "", err
	}

	signed, err := sender.SignPSBT(tx.Packet)
	if err != nil {
		return "", err
	}

	txid, err := bc.node.Provider().Broadcast(ctx, signed)
	if err != nil {
		return "", err
	}

	return txid.String(), nil
}

// GetHotWalletAddresses returns the bridging address.
func (bc *TestBitcoinChain) GetHotWalletAddresses() []string {
	return []string{bc.bridgeAddr}
}

// GetAdminPrivateKey returns the key of the admin wallet (regtest only), funded by FundWallets.
func (bc *TestBitcoinChain) GetAdminPrivateKey() (string, error) {
	return bc.admin.PrivateKeyHex(), nil
}

// GetBridgingFee returns the bridging fee unchanged: unlike Cardano, Bitcoin has no minimum UTXO
// value that would change it.
func (bc *TestBitcoinChain) GetBridgingFee(
	_ context.Context, _ string, _ []carsendtx.BridgingTxReceiver, bridgingFee *big.Int, _ *big.Int, _ string,
) (*big.Int, error) {
	return bridgingFee, nil
}

// CreateMetadata returns nothing: a Bitcoin deposit carries a SKY note, not Cardano metadata.
func (bc *TestBitcoinChain) CreateMetadata(
	_ string, _ string, _ []carsendtx.BridgingTxReceiver, _ *big.Int, _ *big.Int,
) ([]byte, error) {
	return nil, nil
}

// bitcoinServer adapts the Bitcoin node to ITestApexChainServer.
type bitcoinServer struct {
	node *btcfw.Node
}

func (s *bitcoinServer) Stop(_ ...bool) error {
	return s.node.Stop()
}

func (s *bitcoinServer) Start() error {
	return errors.New("restarting the bitcoin node is not supported")
}

// GetServerMust returns the node as the chain server. Only index 0 exists.
func (bc *TestBitcoinChain) GetServerMust(t *testing.T, indx int) ITestApexChainServer {
	t.Helper()

	if bc.node == nil || indx != 0 {
		t.Fatalf("bitcoin chain has one server (index 0) once running, requested %d", indx)
	}

	return &bitcoinServer{node: bc.node}
}

// GetIndexer returns the dummy indexer: Bitcoin blocks are not indexed by the e2e framework.
func (bc *TestBitcoinChain) GetIndexer() e2eindexer.TxsExecutedComponent {
	return bc.indexer
}

// GetExistingStakePools returns nothing: Bitcoin has no stake pools.
func (bc *TestBitcoinChain) GetExistingStakePools(t *testing.T, _ context.Context) []string {
	t.Helper()

	return []string{}
}

// GetBridgingStakeAddressInfo returns an empty result: Bitcoin has no stake addresses.
func (bc *TestBitcoinChain) GetBridgingStakeAddressInfo(
	t *testing.T, _ context.Context, _ uint8, _ bool,
) (carwallet.QueryStakeAddressInfo, error) {
	t.Helper()

	return carwallet.QueryStakeAddressInfo{}, nil
}

// GetAddressToBridgeTo returns the bridging address.
func (bc *TestBitcoinChain) GetAddressToBridgeTo(_ context.Context, _ bool) (string, error) {
	return bc.bridgeAddr, nil
}

// GetMintableTokens returns nothing: wBTC is minted on the other chains, not on Bitcoin.
func (bc *TestBitcoinChain) GetMintableTokens() map[uint16]string {
	return map[uint16]string{}
}

// GetCardanoScriptInfo returns an empty value: Bitcoin has no Cardano script.
func (bc *TestBitcoinChain) GetCardanoScriptInfo() *CardanoScriptInfo {
	return &CardanoScriptInfo{}
}

// GetRelayerAddress returns the address of the relayer's boost wallet.
func (bc *TestBitcoinChain) GetRelayerAddress() string {
	bc.mu.Lock()
	defer bc.mu.Unlock()

	return bc.relayerAddr
}

// GetCustodialAddress returns nothing: Bitcoin has no custodial address.
func (bc *TestBitcoinChain) GetCustodialAddress() string {
	return ""
}

// SetCustodialNFT does nothing: Bitcoin has no custodial NFT.
func (bc *TestBitcoinChain) SetCustodialNFT(_ carwallet.Token) {}

// GetTreasuryAddress returns the treasury address.
func (bc *TestBitcoinChain) GetTreasuryAddress() string {
	return bc.config.TreasuryAddress
}

func trim0x(s string) string {
	if len(s) >= 2 && s[0] == '0' && (s[1] == 'x' || s[1] == 'X') {
		return s[2:]
	}

	return s
}
