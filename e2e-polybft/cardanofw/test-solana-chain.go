package cardanofw

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/0xPolygon/polygon-edge/contracts"
	"github.com/0xPolygon/polygon-edge/crypto"
	"github.com/0xPolygon/polygon-edge/e2e-polybft/e2eindexer"
	"github.com/0xPolygon/polygon-edge/e2e-polybft/solanafw"
	carsendtx "github.com/Ethernal-Tech/cardano-infrastructure/sendtx"
	carwallet "github.com/Ethernal-Tech/cardano-infrastructure/wallet"
	solsendtx "github.com/Ethernal-Tech/solana-infrastructure/sendtx"
	"github.com/Ethernal-Tech/solana-infrastructure/sendtx/skyline_program"
	solanawallet "github.com/Ethernal-Tech/solana-infrastructure/wallet"
	binary "github.com/gagliardetto/binary"
	"github.com/gagliardetto/solana-go"
	"github.com/gagliardetto/solana-go/programs/system"
	"github.com/gagliardetto/solana-go/rpc"

	"github.com/stretchr/testify/require"
)

// WSOL (Wrapped SOL) mint address on Solana. 9 decimals.
var wsolMint = solana.MustPublicKeyFromBase58(WSOLMintAddress)

const (
	solanaProgramDir         = "skyline-solana-programs"
	solanaProgramBuildPath   = "program_build/skyline_program_latest.so"
	solanaProgramKeypairPath = "program_build/skyline_program-keypair.json"
	solanaProgramUpgradePath = "program_build/skyline_program_prev.so"

	// SolanaProgramUpgradeVersion is written to the program config when UpgradeProgram deploys
	// solanaProgramBuildPath; keep it equal to the version of that build.
	SolanaProgramUpgradeVersion = "1.1.0"

	// Security-test fixture: an attacker-owned program that emits its instruction data as a
	// "Program data:" log line (see e2e-polybft/solanafw/malicious-logger-src).
	maliciousLoggerSOPath      = "malicious_logger.so"
	maliciousLoggerKeypairPath = "malicious_logger-keypair.json"

	TreasuryAddress = "AXXWYCH6PNm6AGjaasPG1maarfQvRedSw18wj91Nem1F"

	MaxConfirmationWaitTime = 3 * time.Minute

	solanaFixedSupplyMintAmount = "1000000000000000"
)

// anchorEventIxTag is Anchor's EVENT_IX_TAG (0x1d9acb512ea545e4) in little-endian, the prefix of the
// instruction data of the self-CPI through which emit_cpi! emits an event.
var anchorEventIxTag = []byte{0xe4, 0x45, 0xa5, 0x2e, 0x51, 0xcb, 0x9a, 0x1d}

type TestSolanaChainConfig struct {
	ChainID             string
	IsEnabled           bool
	DeployLatestProgram bool

	InitialHotWalletAmount *big.Int
	FundAmount             *big.Int
	PreminesAddresses      []string
	StartingPort           int

	MinBridgingFee         *big.Int
	MinBridgingAmount      *big.Int
	MinTokenBridgingAmount *big.Int
	MinOperationFee        *big.Int
	MinFeeForBriding       *big.Int
	CurrencyID             uint16

	TreasuryAddress solana.PublicKey

	TokensMint map[uint16]string

	// Human readable names of tokens that should be mintable on this chain
	MintableTokens   map[uint16]string
	LockUnlockTokens map[uint16]string

	// Disables the rate limiting for the solana chain tracker.
	// Should be set to true only for local testing.
	DisableTrackRateLimiting bool
}

func NewSolanaChainConfig(enabled bool) *TestSolanaChainConfig {
	return &TestSolanaChainConfig{
		ChainID:                ChainIDSolana,
		IsEnabled:              enabled,
		DeployLatestProgram:    true,
		StartingPort:           8899,
		InitialHotWalletAmount: SolanaToWei(big.NewInt(1000)),
		FundAmount:             LamportToWei(SolanaToLamport(big.NewInt(100000))),
		MinBridgingFee:         big.NewInt(7000000), // 0.007 SOL
		MinBridgingAmount:      big.NewInt(1000),    // 0.000001 SOL
		MinTokenBridgingAmount: big.NewInt(1000),    // 0.000001 SOL
		MinOperationFee:        big.NewInt(1500000), // 0.0015 SOL
		MinFeeForBriding:       big.NewInt(3500000), // 0.0035 SOL
		CurrencyID:             WSOLTokenID,
		TreasuryAddress:        solana.MustPublicKeyFromBase58(TreasuryAddress),
		TokensMint: map[uint16]string{
			WSOLTokenID: WSOLMintAddress, // by default add wSOL to the tokens mint map
			SOLTokenID:  skyline_program.NATIVE_SOL_MINT.String(),
		},

		LockUnlockTokens: map[uint16]string{
			WSOLTokenID: WSOLANATokenName,
			SOLTokenID:  SOLANATokenName,
		},

		MintableTokens: map[uint16]string{
			SAP3XTokenID: SAP3XTokenName,
			VSTokenID:    VSTokenName,
			VS1TokenID:   VS1TokenName,
			NSTokenID:    NSTokenName,
		},

		DisableTrackRateLimiting: true,
	}
}

func NewRemoteSolanaChainConfig(
	isEnabled bool, minBridgingFeeAmount, minOperationFee *big.Int, treasuryAddress string) *TestSolanaChainConfig {
	return &TestSolanaChainConfig{
		IsEnabled:       isEnabled,
		ChainID:         ChainIDSolana,
		MinBridgingFee:  minBridgingFeeAmount,
		MinOperationFee: minOperationFee,
		TreasuryAddress: solana.MustPublicKeyFromBase58(treasuryAddress),
		CurrencyID:      WSOLTokenID,
		LockUnlockTokens: map[uint16]string{
			WSOLTokenID: WSOLANATokenName,
		},
		MintableTokens: map[uint16]string{
			SAP3XTokenID: SAP3XTokenName,
		},
		TokensMint:               map[uint16]string{},
		DisableTrackRateLimiting: false,
	}
}

type TestSolanaChain struct {
	config      *TestSolanaChainConfig
	provider    *solanawallet.Provider
	relayerAddr string
	cluster     *solanafw.TestSolanaCluster
	admin       *solanawallet.Wallet
	// upgradeAuthority is the BPF loader upgrade authority of the program; it starts as admin
	// and moves independently of the bridge admin (set-upgrade-authority vs set-authority).
	upgradeAuthority *solanawallet.Wallet
	jsonRPCAddr      string
	gatewayAddr      string
	indexer          e2eindexer.TxsExecutedComponent
	programID        string

	bridgeURL      string
	chainIDsConfig string
}

var _ ITestApexChain = (*TestSolanaChain)(nil)

func NewTestSolanaChain(config *TestSolanaChainConfig) (ITestApexChain, error) {
	if !config.IsEnabled {
		getFlag := func(suffix string) string {
			return fmt.Sprintf("--%s-%s", config.ChainID, suffix)
		}

		return NewTestApexChainDummy([]string{
			getFlag("node-url"), localhostURL,
		}), nil
	}

	// Generate a new admin wallet
	admin, err := solanawallet.NewWallet()
	if err != nil {
		return nil, err
	}

	return &TestSolanaChain{
		config:           config,
		admin:            admin,
		upgradeAuthority: admin,
		indexer:          e2eindexer.NewTxsExecutedComponentDummy(),
	}, nil
}

func NewRemoteTestSolanaChain(
	programID, jsonRPCURL, relayerAddress, treasuryAddress string,
	minBridgingFee, minOperationFee *big.Int,
) *TestSolanaChain {
	return &TestSolanaChain{
		config: NewRemoteSolanaChainConfig(
			true, minBridgingFee, minOperationFee, treasuryAddress),
		relayerAddr: relayerAddress,
		jsonRPCAddr: jsonRPCURL,
		programID:   programID,
		indexer:     e2eindexer.NewTxsExecutedComponentDummy(),
	}
}

func (sc *TestSolanaChain) GetTxProvider() (*solanawallet.Provider, error) {
	if sc.provider == nil {
		provider, err := solanawallet.NewProvider(sc.jsonRPCAddr, nil)
		if err != nil {
			return nil, fmt.Errorf("new provider: %w", err)
		}

		sc.provider = provider
	}

	return sc.provider, nil
}

func (sc *TestSolanaChain) GetTreasuryAddress() string {
	return sc.config.TreasuryAddress.String()
}

func (sc *TestSolanaChain) GetVaultAddress() (string, error) {
	programPubKey, err := solanawallet.PublicKeyFromAddress(sc.programID)
	if err != nil {
		return "", fmt.Errorf("parse program public key: %w", err)
	}

	vaultPda, _, err := solana.FindProgramAddress(
		[][]byte{[]byte("vault")},
		programPubKey,
	)
	if err != nil {
		return "", fmt.Errorf("derive vault PDA: %w", err)
	}

	return vaultPda.String(), nil
}

func (sc *TestSolanaChain) BridgingRequest(params BridgingRequestParams) (string, error) {
	txProvider, err := sc.GetTxProvider()
	if err != nil {
		return "", err
	}

	txSender := solsendtx.NewTxSender(txProvider, &solsendtx.ChainConfig{
		TreasuryAddress: sc.config.TreasuryAddress,
	})

	tx, senderWallet, err := sc.createBridgingRequestTx(params, txProvider, txSender)
	if err != nil {
		return "", err
	}

	_, err = tx.Sign(func(key solana.PublicKey) *solana.PrivateKey {
		return &senderWallet.PrivateKey
	})
	if err != nil {
		return "", fmt.Errorf("sign instruction: %w", err)
	}

	sig, err := txSender.SendTx(params.Ctx, tx)
	if err != nil {
		return "", err
	}

	if err := txProvider.WaitForSignature(params.Ctx, *sig, rpc.CommitmentFinalized, MaxConfirmationWaitTime); err != nil {
		return "", fmt.Errorf("wait for bridging request confirmation: %w", err)
	}

	return sig.String(), nil
}

// BridgingRequestWithFailingInstruction sends a bridging request followed by an instruction that always fails.
// The whole transaction reverts on chain (nothing is locked), but its inner instructions still contain the
// emit_cpi! self-CPI carrying the BridgeRequestEvent emitted by bridge_request before the failure. Preflight
// is skipped so the failed transaction lands on chain. Returns the signature once the failed transaction is
// finalized.
func (sc *TestSolanaChain) BridgingRequestWithFailingInstruction(params BridgingRequestParams) (string, error) {
	txProvider, err := sc.GetTxProvider()
	if err != nil {
		return "", err
	}

	txSender := solsendtx.NewTxSender(txProvider, &solsendtx.ChainConfig{
		TreasuryAddress: sc.config.TreasuryAddress,
	})

	bridgingTx, senderWallet, err := sc.createBridgingRequestTx(params, txProvider, txSender)
	if err != nil {
		return "", err
	}

	instructions := make([]solana.Instruction, 0, len(bridgingTx.Message.Instructions)+1)

	for _, compiled := range bridgingTx.Message.Instructions {
		programID, err := bridgingTx.Message.Program(compiled.ProgramIDIndex)
		if err != nil {
			return "", fmt.Errorf("resolve program id: %w", err)
		}

		accounts, err := compiled.ResolveInstructionAccounts(&bridgingTx.Message)
		if err != nil {
			return "", fmt.Errorf("resolve instruction accounts: %w", err)
		}

		instructions = append(instructions, solana.NewInstruction(programID, accounts, compiled.Data))
	}

	// transferring more lamports than the sender can ever have always fails
	instructions = append(instructions, system.NewTransferInstruction(
		math.MaxUint64, senderWallet.PublicKey, solana.NewWallet().PublicKey()).Build())

	tx, err := solana.NewTransaction(instructions, bridgingTx.Message.RecentBlockhash,
		solana.TransactionPayer(senderWallet.PublicKey))
	if err != nil {
		return "", fmt.Errorf("build transaction: %w", err)
	}

	_, err = tx.Sign(func(key solana.PublicKey) *solana.PrivateKey {
		return &senderWallet.PrivateKey
	})
	if err != nil {
		return "", fmt.Errorf("sign instruction: %w", err)
	}

	rpcClient := rpc.New(sc.jsonRPCAddr)

	sig, err := rpcClient.SendTransactionWithOpts(params.Ctx, tx, rpc.TransactionOpts{
		SkipPreflight: true,
	})
	if err != nil {
		return "", fmt.Errorf("send transaction: %w", err)
	}

	maxSupportedTxVersion := uint64(0)
	timeout := time.After(MaxConfirmationWaitTime)

	for {
		txResult, err := rpcClient.GetTransaction(params.Ctx, sig, &rpc.GetTransactionOpts{
			Commitment:                     rpc.CommitmentFinalized,
			MaxSupportedTransactionVersion: &maxSupportedTxVersion,
		})
		if err == nil && txResult != nil && txResult.Meta != nil {
			if txResult.Meta.Err == nil {
				return "", fmt.Errorf("transaction %s was expected to fail but succeeded", sig)
			}

			hasEvent, err := sc.hasEmitCPIEvent(txResult)
			if err != nil {
				return "", fmt.Errorf("read events of transaction %s: %w", sig, err)
			}

			if hasEvent {
				return sig.String(), nil
			}

			return "", fmt.Errorf("failed transaction %s has no event in inner instructions: %v",
				sig, txResult.Meta.LogMessages)
		} else if err != nil && !errors.Is(err, rpc.ErrNotFound) {
			return "", fmt.Errorf("get transaction %s: %w", sig, err)
		}

		select {
		case <-params.Ctx.Done():
			return "", params.Ctx.Err()
		case <-timeout:
			return "", fmt.Errorf("timeout while waiting for transaction: %s", sig)
		case <-time.After(time.Second):
		}
	}
}

// hasEmitCPIEvent reports whether the transaction's inner instructions contain an emit_cpi! self-CPI of the
// bridge program, i.e. an event the tracker would read.
func (sc *TestSolanaChain) hasEmitCPIEvent(txResult *rpc.GetTransactionResult) (bool, error) {
	tx, err := txResult.Transaction.GetTransaction()
	if err != nil {
		return false, fmt.Errorf("decode transaction: %w", err)
	}

	programID, err := solana.PublicKeyFromBase58(sc.programID)
	if err != nil {
		return false, fmt.Errorf("parse program id: %w", err)
	}

	keys := tx.Message.AccountKeys

	for _, group := range txResult.Meta.InnerInstructions {
		for _, ix := range group.Instructions {
			if int(ix.ProgramIDIndex) < len(keys) && keys[ix.ProgramIDIndex].Equals(programID) &&
				bytes.HasPrefix(ix.Data, anchorEventIxTag) {
				return true, nil
			}
		}
	}

	return false, nil
}

// DeployMaliciousLoggerProgram deploys the security-test fixture program (solanafw/malicious_logger.so)
// with the given wallet as both fee payer and upgrade authority, i.e. a program owned by the attacker.
// Its single instruction emits its instruction data verbatim as a "Program data:" log line. It returns
// the deployed program id.
func (sc *TestSolanaChain) DeployMaliciousLoggerProgram(ctx context.Context, feePayerPrivKey string) (string, error) {
	wallet, err := solanawallet.NewWalletFromPrivateKey(feePayerPrivKey)
	if err != nil {
		return "", err
	}

	keyFile, err := writeSolanaKeypairFile(wallet.PrivateKey)
	if err != nil {
		return "", err
	}

	defer os.Remove(keyFile)

	args := []string{
		"program", "deploy", filepath.Join("..", "solanafw", maliciousLoggerSOPath),
		"--url", sc.jsonRPCAddr,
		"--keypair", keyFile,
		"--program-id", filepath.Join("..", "solanafw", maliciousLoggerKeypairPath),
		"--upgrade-authority", keyFile,
		commitmentFlag, ConfirmationStrategyFinalized,
	}

	var b bytes.Buffer

	if err := RunCommandContext(ctx, "solana", args, io.MultiWriter(os.Stdout, &b)); err != nil {
		return "", fmt.Errorf("deploy malicious logger program: %w", err)
	}

	match := regexp.MustCompile(`Program Id:\s*(\S+)`).FindStringSubmatch(b.String())
	if match == nil {
		return "", fmt.Errorf("program id not found in deploy output: %s", b.String())
	}

	return match[1], nil
}

// writeSolanaKeypairFile writes a solana private key to a temp file as the JSON uint8 array the solana
// CLI expects, and returns its path. The caller is responsible for removing it.
func writeSolanaKeypairFile(pk solana.PrivateKey) (string, error) {
	f, err := os.CreateTemp(os.TempDir(), "sol-key-*.json")
	if err != nil {
		return "", err
	}

	defer f.Close()

	content := strings.ReplaceAll(fmt.Sprintf("%v", []byte(pk)), " ", ",")
	if _, err := f.Write([]byte(content)); err != nil {
		return "", err
	}

	return f.Name(), nil
}

// ForgeBridgeRequestEvent encodes a skyline BridgeRequestEvent exactly as the program's emit! would put
// it into a "Program data:" log line: the 8-byte event discriminator followed by the borsh-serialized
// event. The bytes are meant to be emitted by an unrelated (attacker) program so the tracker, which does
// not check which program wrote the line, mis-attributes them to the skyline program.
func ForgeBridgeRequestEvent(event skyline_program.BridgeRequestEvent) ([]byte, error) {
	buf := new(bytes.Buffer)
	encoder := binary.NewBorshEncoder(buf)

	disc := skyline_program.Event_BridgeRequestEvent
	if err := encoder.WriteBytes(disc[:], false); err != nil {
		return nil, fmt.Errorf("write discriminator: %w", err)
	}

	if err := event.MarshalWithEncoder(encoder); err != nil {
		return nil, fmt.Errorf("marshal forged event: %w", err)
	}

	return buf.Bytes(), nil
}

// SendForgedBridgeRequest sends one transaction that (1) makes a genuine, successful skyline
// bridge_request described by realParams, so the transaction carries a top-level skyline instruction,
// and (2) invokes the attacker-owned maliciousProgramID with forgedEventData, which the program emits
// verbatim as a "Program data:" log line. The transaction succeeds on chain and the skyline program
// never emitted the forged event. Preflight is skipped. It returns the signature once finalized.
func (sc *TestSolanaChain) SendForgedBridgeRequest(
	realParams BridgingRequestParams, maliciousProgramID string, forgedEventData []byte,
) (string, error) {
	txProvider, err := sc.GetTxProvider()
	if err != nil {
		return "", err
	}

	txSender := solsendtx.NewTxSender(txProvider, &solsendtx.ChainConfig{
		TreasuryAddress: sc.config.TreasuryAddress,
	})

	bridgingTx, senderWallet, err := sc.createBridgingRequestTx(realParams, txProvider, txSender)
	if err != nil {
		return "", err
	}

	instructions := make([]solana.Instruction, 0, len(bridgingTx.Message.Instructions)+1)

	for _, compiled := range bridgingTx.Message.Instructions {
		programID, err := bridgingTx.Message.Program(compiled.ProgramIDIndex)
		if err != nil {
			return "", fmt.Errorf("resolve program id: %w", err)
		}

		accounts, err := compiled.ResolveInstructionAccounts(&bridgingTx.Message)
		if err != nil {
			return "", fmt.Errorf("resolve instruction accounts: %w", err)
		}

		instructions = append(instructions, solana.NewInstruction(programID, accounts, compiled.Data))
	}

	maliciousPubKey, err := solana.PublicKeyFromBase58(maliciousProgramID)
	if err != nil {
		return "", fmt.Errorf("parse malicious program id: %w", err)
	}

	// The attacker program emits the forged BridgeRequestEvent bytes as a "Program data:" log line.
	instructions = append(instructions,
		solana.NewInstruction(maliciousPubKey, solana.AccountMetaSlice{}, forgedEventData))

	tx, err := solana.NewTransaction(instructions, bridgingTx.Message.RecentBlockhash,
		solana.TransactionPayer(senderWallet.PublicKey))
	if err != nil {
		return "", fmt.Errorf("build transaction: %w", err)
	}

	if _, err := tx.Sign(func(key solana.PublicKey) *solana.PrivateKey {
		return &senderWallet.PrivateKey
	}); err != nil {
		return "", fmt.Errorf("sign instruction: %w", err)
	}

	rpcClient := rpc.New(sc.jsonRPCAddr)

	sig, err := rpcClient.SendTransactionWithOpts(realParams.Ctx, tx, rpc.TransactionOpts{
		SkipPreflight: true,
	})
	if err != nil {
		return "", fmt.Errorf("send transaction: %w", err)
	}

	maxSupportedTxVersion := uint64(0)
	timeout := time.After(MaxConfirmationWaitTime)

	for {
		txResult, err := rpcClient.GetTransaction(realParams.Ctx, sig, &rpc.GetTransactionOpts{
			Commitment:                     rpc.CommitmentFinalized,
			MaxSupportedTransactionVersion: &maxSupportedTxVersion,
		})
		if err == nil && txResult != nil && txResult.Meta != nil {
			if txResult.Meta.Err != nil {
				return "", fmt.Errorf("forged-event transaction %s failed on chain: %v", sig, txResult.Meta.Err)
			}

			return sig.String(), nil
		} else if err != nil && !errors.Is(err, rpc.ErrNotFound) {
			return "", fmt.Errorf("get transaction %s: %w", sig, err)
		}

		select {
		case <-realParams.Ctx.Done():
			return "", realParams.Ctx.Err()
		case <-timeout:
			return "", fmt.Errorf("timeout while waiting for transaction: %s", sig)
		case <-time.After(time.Second):
		}
	}
}

func (sc *TestSolanaChain) createBridgingRequestTx(
	params BridgingRequestParams, txProvider *solanawallet.Provider, txSender *solsendtx.TxSender,
) (*solana.Transaction, *solanawallet.Wallet, error) {
	txReceivers := make([]solsendtx.BridgingTxReceiver, 0, len(params.Receivers))
	for addr, amount := range params.Receivers {
		txReceivers = append(txReceivers, solsendtx.BridgingTxReceiver{
			Address: addr,
			TokenAmount: solanawallet.TokenAmount{
				TokenID: amount.TokenID,
				Amount:  WeiToLamport(amount.Amount).Uint64(),
			},
		})
	}

	senderWallet, err := solanawallet.NewWalletFromPrivateKey(params.PrivateKey)
	if err != nil {
		return nil, nil, err
	}

	txDto := solsendtx.BridgeRequestDto{
		Ctx:          params.Ctx,
		ProgramID:    solana.MustPublicKeyFromBase58(sc.programID),
		DstChainID:   params.DestChainID,
		SenderAddr:   senderWallet.PublicKey.String(),
		Receivers:    txReceivers,
		BridgingFee:  params.FeeAmount.Uint64(),
		OperationFee: params.OperationFee.Uint64(),
	}

	recentBlockhash, err := txProvider.GetLatestBlockhash(params.Ctx)
	if err != nil {
		return nil, nil, err
	}

	tx, err := txSender.CreateTx(
		params.Ctx, senderWallet.PublicKey,
		solsendtx.InstructionTypeBridgingRequest,
		recentBlockhash,
		txDto,
	)
	if err != nil {
		return nil, nil, err
	}

	return tx, senderWallet, nil
}

// ChainID implements ITestApexChain.
func (sc *TestSolanaChain) ChainID() string {
	return sc.config.ChainID
}

func (sc *TestSolanaChain) CreateAddresses(bladeAdmin *crypto.ECDSAKey, bridgeURL string, chainIDsConfig string) error {
	sc.bridgeURL = bridgeURL
	sc.chainIDsConfig = chainIDsConfig

	return nil
}

func (sc *TestSolanaChain) CreateMetadata(senderAddr string,
	dstChainID string, receivers []carsendtx.BridgingTxReceiver,
	bridgingFee *big.Int, operationFee *big.Int) ([]byte, error) {
	return nil, nil
}

func (sc *TestSolanaChain) CreateWallets(validator *TestApexValidator) error {
	var (
		err error
	)

	if RunRelayerOnValidatorID == validator.ID {
		sc.relayerAddr, err = validator.RelayerWalletCreate(sc.ChainID())
		if err != nil {
			return err
		}
	}

	_, err = validator.SolanaWalletCreate(sc.ChainID())
	if err != nil {
		return err
	}

	return nil
}

func (sc *TestSolanaChain) DeployMintingContract(ctx context.Context, chainIDsConfig string) error {
	// Program must be deployed here since during InitContracts the wallets are not yet funded
	// 1. Save admin private key to temp file as JSON array of uint8 (e.g. [38,32,44,...])
	adminPkFile, err := os.CreateTemp(os.TempDir(), "admin-pk-*.json")
	if err != nil {
		return fmt.Errorf("create temp file: %w", err)
	}

	defer adminPkFile.Close()

	pkString := fmt.Sprintf("%v", []byte(sc.admin.PrivateKey))
	pkString = strings.ReplaceAll(pkString, " ", ",")

	if _, err := adminPkFile.Write([]byte(pkString)); err != nil {
		return fmt.Errorf("write admin private key: %w", err)
	}

	adminBalanceBefore, err := sc.GetAddressBalance(ctx, sc.admin.PublicKey.String())
	if err != nil {
		return fmt.Errorf("get admin balance before deploying program: %w", err)
	}

	buildPath := filepath.Join("..", "..", solanaProgramDir, solanaProgramBuildPath)
	if !sc.config.DeployLatestProgram {
		buildPath = filepath.Join("..", "..", solanaProgramDir, solanaProgramUpgradePath)
	}

	params := []string{
		deploySolanaCommand,
		"deploy-program",
		urlFlag, sc.jsonRPCAddr,
		feePayerFlag, adminPkFile.Name(),
		keyFlag, filepath.Join("..", "..", solanaProgramDir, solanaProgramKeypairPath),
		programIDFlag, skyline_program.ProgramID.String(),
		"--build-path", buildPath,
		commitmentFlag, ConfirmationStrategyFinalized,
		adminKeyFlag, adminPkFile.Name(),
		bridgeURLFlag, sc.bridgeURL,
		"--bridge-addr", contracts.Bridge.String(),
		chainIDsConfigFlag, chainIDsConfig,
		"--last-id", "0",
		minOperationFeeFlag, strconv.Itoa(int(sc.config.MinOperationFee.Uint64())),
		minFeeForBridgingFlag, strconv.Itoa(int(sc.config.MinBridgingFee.Uint64())),
		"--min-amount-to-bridge", strconv.Itoa(int(sc.config.MinTokenBridgingAmount.Uint64())),
		treasuryAddressFlag, sc.config.TreasuryAddress.String(),
		confirmationTimeoutSecondsFlag, strconv.Itoa(int(MaxConfirmationWaitTime.Seconds())),
	}

	var b bytes.Buffer

	err = RunCommand(ResolveApexBridgeBinary(), params, io.MultiWriter(os.Stdout, &b))
	if err != nil {
		return err
	}

	output := b.String()

	reProgramID := regexp.MustCompile(`Program Id:\s*(\S+)`)

	programIDMatch := reProgramID.FindStringSubmatch(output)
	if programIDMatch == nil {
		return fmt.Errorf("program ID not found in output")
	}

	programID := programIDMatch[1]

	sc.programID = programID

	adminBalanceAfter, err := sc.GetAddressBalance(ctx, sc.admin.PublicKey.String())
	if err != nil {
		return fmt.Errorf("get admin balance after deploying program: %w", err)
	}

	diff := new(big.Int).Sub(adminBalanceBefore["lovelace"], adminBalanceAfter["lovelace"])
	fmt.Println("Program deployment cost: ", WeiToLamport(diff))

	if err := sc.deployLockUnlockTokens(ctx); err != nil {
		return fmt.Errorf("deploy mintable tokens: %w", err)
	}

	if err := sc.registerTokens(); err != nil {
		return fmt.Errorf("register tokens: %w", err)
	}

	if err := sc.hotWalletIncrementFunding(ctx); err != nil {
		return fmt.Errorf("increment hot wallet funding: %w", err)
	}

	return nil
}

func (sc *TestSolanaChain) hotWalletIncrementFunding(ctx context.Context) error {
	adminBalance, err := sc.GetAddressBalanceWithTokenName(ctx, sc.admin.PublicKey.String(), WSOLMintAddress)
	if err != nil {
		return fmt.Errorf("get admin balance: %w", err)
	}

	fmt.Printf("admin balance: %s\n", adminBalance)

	if adminBalance[WSOLMintAddress].Cmp(sc.config.InitialHotWalletAmount) < 0 {
		return fmt.Errorf("admin balance is less than initial hot wallet amount")
	}

	fmt.Printf("initial hot wallet amount: %s\n", sc.config.InitialHotWalletAmount.String())

	adminPkFile, err := os.CreateTemp(os.TempDir(), "admin-pk-*.json")
	if err != nil {
		return fmt.Errorf("create temp file: %w", err)
	}

	defer adminPkFile.Close()

	pkString := fmt.Sprintf("%v", []byte(sc.admin.PrivateKey))
	pkString = strings.ReplaceAll(pkString, " ", ",")

	if _, err := adminPkFile.Write([]byte(pkString)); err != nil {
		return fmt.Errorf("write admin private key: %w", err)
	}

	for tokenID, tokenName := range sc.config.LockUnlockTokens {
		if tokenName != WSOLANATokenName && tokenName != SOLANATokenName {
			continue
		}

		hotWalletIncrementParams := []string{
			deploySolanaCommand,
			"hot-wallet-increment",
			urlFlag, sc.jsonRPCAddr,
			keyFlag, adminPkFile.Name(),
			"--mint", sc.config.TokensMint[tokenID],
			programIDFlag, sc.programID,
			amountFlag, strconv.Itoa(int(WeiToLamport(sc.config.InitialHotWalletAmount).Uint64())),
		}

		var b bytes.Buffer

		err = RunCommand(ResolveApexBridgeBinary(), hotWalletIncrementParams, io.MultiWriter(os.Stdout, &b))
		if err != nil {
			return fmt.Errorf("increment hot wallet funding: %w", err)
		}

		fmt.Printf("incremented hot wallet funding for token %d with name %s on Solana\n", tokenID, tokenName)
	}

	return nil
}

func (sc *TestSolanaChain) deployLockUnlockTokens(ctx context.Context) error {
	provider, err := sc.GetTxProvider()
	if err != nil {
		return fmt.Errorf("get tx provider: %w", err)
	}

	for tokenID, tokenName := range sc.config.LockUnlockTokens {
		if tokenName == WSOLANATokenName || tokenName == SOLANATokenName {
			// wSOL already exists on chain, so we don't need to deploy it again
			continue
		}

		fmt.Printf("deploying lock/unlock token %d with name %s on Solana\n", tokenID, tokenName)

		tokenMint, err := sc.createSPLToken(ctx, provider)
		if err != nil {
			return fmt.Errorf("create lock/unlock token %d (%s): %w", tokenID, tokenName, err)
		}

		fmt.Printf("deployed lock/unlock token %d with name %s on Solana with mint %s\n", tokenID, tokenName, tokenMint)

		sc.config.TokensMint[tokenID] = tokenMint
	}

	return nil
}

func (sc *TestSolanaChain) createSPLToken(
	ctx context.Context,
	provider *solanawallet.Provider,
) (string, error) {
	adminPkFile, err := os.CreateTemp(os.TempDir(), "solana-admin-pk-*.json")
	if err != nil {
		return "", fmt.Errorf("create temp keypair file: %w", err)
	}

	defer os.Remove(adminPkFile.Name())
	defer adminPkFile.Close()

	pkString := fmt.Sprintf("%v", []byte(sc.admin.PrivateKey))
	pkString = strings.ReplaceAll(pkString, " ", ",")

	if _, err := adminPkFile.Write([]byte(pkString)); err != nil {
		return "", fmt.Errorf("write keypair file: %w", err)
	}

	if err := adminPkFile.Sync(); err != nil {
		return "", fmt.Errorf("sync keypair file: %w", err)
	}

	// 1. Create SPL token
	createTokenArgs := []string{
		"create-token",
		urlFlag, sc.jsonRPCAddr,
		feePayerFlag, adminPkFile.Name(),
		ownerFlag, adminPkFile.Name(),
		"--decimals", strconv.Itoa(int(solana.SolDecimals)),
	}

	createTokenOutput, err := sc.runSPLTokenCommandAndWait(ctx, provider, createTokenArgs...)
	if err != nil {
		return "", fmt.Errorf("create token: %w", err)
	}

	mintAddress, err := parseSPLTokenMintAddress(createTokenOutput)
	if err != nil {
		return "", fmt.Errorf("parse mint address: %w", err)
	}

	// 2. Mint token to admin's ATA
	adminPubKey, err := solanawallet.PublicKeyFromAddress(sc.admin.PublicKey.String())
	if err != nil {
		return "", fmt.Errorf("parse admin public key: %w", err)
	}

	mintPubKey, err := solanawallet.PublicKeyFromAddress(mintAddress)
	if err != nil {
		return "", fmt.Errorf("parse mint public key: %w", err)
	}

	adminATA, _, err := solanawallet.FindAssociatedTokenAddress(adminPubKey, mintPubKey)
	if err != nil {
		return "", fmt.Errorf("find admin ATA: %w", err)
	}

	createAccountArgs := []string{
		"create-account", mintAddress,
		urlFlag, sc.jsonRPCAddr,
		feePayerFlag, adminPkFile.Name(),
		ownerFlag, sc.admin.PublicKey.String(),
	}
	if _, err := sc.runSPLTokenCommandAndWait(ctx, provider, createAccountArgs...); err != nil {
		return "", fmt.Errorf("create admin token account: %w", err)
	}

	mintArgs := []string{
		mintName, mintAddress, solanaFixedSupplyMintAmount, adminATA.String(),
		urlFlag, sc.jsonRPCAddr,
		feePayerFlag, adminPkFile.Name(),
		ownerFlag, adminPkFile.Name(),
	}
	if _, err := sc.runSPLTokenCommandAndWait(ctx, provider, mintArgs...); err != nil {
		return "", fmt.Errorf("mint fixed supply: %w", err)
	}

	// 3. Disable mint authority
	disableMintAuthorityArgs := []string{
		"authorize", mintAddress, mintName, "--disable",
		urlFlag, sc.jsonRPCAddr,
		feePayerFlag, adminPkFile.Name(),
		ownerFlag, adminPkFile.Name(),
	}
	if _, err := sc.runSPLTokenCommandAndWait(ctx, provider, disableMintAuthorityArgs...); err != nil {
		return "", fmt.Errorf("disable mint authority: %w", err)
	}

	adminLockUnlockTokenBalance, err := provider.GetTokenAccountBalance(ctx, adminATA)
	if err != nil {
		return "", fmt.Errorf("get admin lock/unlock token balance: %w", err)
	}

	if adminLockUnlockTokenBalance.Value == nil {
		return "", fmt.Errorf("get admin lock/unlock token balance: nil value")
	}

	fmt.Printf("admin lock/unlock token balance: %s\n", adminLockUnlockTokenBalance.Value.Amount)

	txSender := solsendtx.NewTxSender(provider, &solsendtx.ChainConfig{
		TreasuryAddress: sc.config.TreasuryAddress,
	})

	vaultAddress, err := sc.GetVaultAddress()
	if err != nil {
		return "", err
	}

	// 4. Create program's ATA before sending tokens to it
	if err := sc.ensureReceiverTokenAccount(ctx, provider, txSender,
		sc.admin, vaultAddress, mintAddress); err != nil {
		return "", fmt.Errorf("ensure receiver token account: %w", err)
	}

	// 5. Send tokens to program
	mintAmount, _ := new(big.Int).SetString(solanaFixedSupplyMintAmount, 10)

	if _, err := splTokenTransfer(ctx, provider, txSender, sc.admin, vaultAddress, GenericTokenAmount{
		Token:  carwallet.Token{PolicyID: mintAddress},
		Amount: LamportToWei(mintAmount),
	}); err != nil {
		return "", fmt.Errorf("send tokens to program: %w", err)
	}

	//------------------------------------------------------------------------------------------------

	return mintAddress, nil
}

func (sc *TestSolanaChain) runSPLTokenCommandAndWait(
	ctx context.Context,
	provider *solanawallet.Provider,
	args ...string,
) (string, error) {
	var b bytes.Buffer

	if err := RunCommand(ResolveSPLTokenBinary(), args, io.MultiWriter(os.Stdout, &b)); err != nil {
		return "", err
	}

	output := b.String()

	reSignature := regexp.MustCompile(`Signature:\s*(\S+)`)

	signatureMatch := reSignature.FindStringSubmatch(output)
	if signatureMatch != nil {
		if err := provider.WaitForSignature(
			ctx,
			solana.MustSignatureFromBase58(signatureMatch[1]),
			rpc.CommitmentConfirmed,
			MaxConfirmationWaitTime,
		); err != nil {
			return output, fmt.Errorf("wait for signature confirmation: %w", err)
		}
	}

	return output, nil
}

func parseSPLTokenMintAddress(output string) (string, error) {
	reAddress := regexp.MustCompile(`Address:\s*(\S+)`)

	addressMatch := reAddress.FindStringSubmatch(output)
	if addressMatch != nil {
		return addressMatch[1], nil
	}

	reCreatingToken := regexp.MustCompile(`Creating token\s+(\S+)`)

	creatingTokenMatch := reCreatingToken.FindStringSubmatch(output)
	if creatingTokenMatch != nil {
		return creatingTokenMatch[1], nil
	}

	return "", fmt.Errorf("mint address not found in spl-token output")
}

func (sc *TestSolanaChain) registerTokens() error {
	adminPkFile, err := os.CreateTemp(os.TempDir(), "admin-pk-*.json")
	if err != nil {
		return fmt.Errorf("create temp file: %w", err)
	}

	defer adminPkFile.Close()

	pkString := fmt.Sprintf("%v", []byte(sc.admin.PrivateKey))
	pkString = strings.ReplaceAll(pkString, " ", ",")

	if _, err := adminPkFile.Write([]byte(pkString)); err != nil {
		return fmt.Errorf("write admin private key: %w", err)
	}

	for tokenID, tokenName := range sc.config.LockUnlockTokens {
		if tokenName == SOLANATokenName {
			continue
		}

		tokenMint, ok := sc.config.TokensMint[tokenID]
		if !ok {
			return fmt.Errorf("token %d not found in configured mints", tokenID)
		}

		params := []string{
			deploySolanaCommand,
			"register-lock-unlock-token",
			urlFlag, sc.jsonRPCAddr,
			programIDFlag, sc.programID,
			adminKeyFlag, adminPkFile.Name(),
			treasuryAddressFlag, sc.config.TreasuryAddress.String(),
			tokenIDFlag, strconv.Itoa(int(tokenID)),
			"--token-mint", tokenMint,
			minBridgingAmountFlag, strconv.Itoa(int(sc.config.MinTokenBridgingAmount.Uint64())),
			confirmationTimeoutSecondsFlag, strconv.Itoa(int(MaxConfirmationWaitTime.Seconds())),
		}

		var b bytes.Buffer

		if err := RunCommand(ResolveApexBridgeBinary(), params, io.MultiWriter(os.Stdout, &b)); err != nil {
			return fmt.Errorf("register lock/unlock token %d (%s): %w", tokenID, tokenName, err)
		}

		fmt.Printf("registered token id %d (%s) with mint %s (lock/unlock)\n", tokenID, tokenName, tokenMint)
	}

	for tokenID, tokenName := range sc.config.MintableTokens {
		params := []string{
			deploySolanaCommand,
			"register-mint-burn-token",
			urlFlag, sc.jsonRPCAddr,
			programIDFlag, sc.programID,
			adminKeyFlag, adminPkFile.Name(),
			treasuryAddressFlag, sc.config.TreasuryAddress.String(),
			tokenIDFlag, strconv.Itoa(int(tokenID)),
			tokenNameFlag, tokenName,
			tokenSymbolFlag, tokenName,
			"--token-uri", "",
			"--token-decimals", strconv.Itoa(int(solana.SolDecimals)),
			minBridgingAmountFlag, strconv.Itoa(int(sc.config.MinTokenBridgingAmount.Uint64())),
			confirmationTimeoutSecondsFlag, strconv.Itoa(int(MaxConfirmationWaitTime.Seconds())),
		}

		var b bytes.Buffer

		if err := RunCommand(ResolveApexBridgeBinary(), params, io.MultiWriter(os.Stdout, &b)); err != nil {
			return fmt.Errorf("register mint/burn token %d (%s): %w", tokenID, tokenName, err)
		}

		output := b.String()

		reMintAddress := regexp.MustCompile(`Mint address:\s*(\S+)`)

		mintAddressMatch := reMintAddress.FindStringSubmatch(output)
		if mintAddressMatch == nil {
			return fmt.Errorf("mint address not found in output: %s", output)
		}

		mintAddress := mintAddressMatch[1]

		sc.config.TokensMint[tokenID] = mintAddress

		fmt.Printf("registered token id %d (%s) with mint %s (mint/burn)\n",
			tokenID, tokenName, mintAddress)
	}

	return nil
}

func (sc *TestSolanaChain) FundWallets(ctx context.Context) error {
	if sc.jsonRPCAddr == "" {
		return nil
	}

	provider, err := sc.GetTxProvider()
	if err != nil {
		return fmt.Errorf("get tx provider: %w", err)
	}

	solFundAmount := WeiToLamport(sc.config.FundAmount)

	premineAddresses := sc.config.PreminesAddresses
	premineAddresses = append(premineAddresses, sc.relayerAddr)

	for _, addr := range premineAddresses {
		if err := sc.airdropSOL(ctx, provider, addr, solFundAmount); err != nil {
			return fmt.Errorf("airdrop SOL to %s: %w", addr, err)
		}
	}

	// Fund the admin wallet with SOL, wrap to wSOL, send to premine wallets
	solFundAmount = solFundAmount.Mul(solFundAmount, big.NewInt(int64(len(sc.config.PreminesAddresses)+3)))
	solFundAmount = solFundAmount.Add(solFundAmount, WeiToLamport(sc.config.InitialHotWalletAmount))

	if err := sc.airdropSOL(ctx, provider, sc.admin.PublicKey.String(), solFundAmount); err != nil {
		return fmt.Errorf("airdrop SOL to admin: %w", err)
	}

	wrapSolAmount := solFundAmount.Mul(
		WeiToLamport(sc.config.FundAmount),
		big.NewInt(int64(len(sc.config.PreminesAddresses)+1)),
	)
	wrapSolAmount = wrapSolAmount.Add(wrapSolAmount, WeiToLamport(sc.config.InitialHotWalletAmount))

	// wrap SOL to wSOL
	if err := sc.wrapSOL(ctx, provider, sc.admin, wrapSolAmount); err != nil {
		return fmt.Errorf("wrap SOL: %w", err)
	}

	// send wSOL to premine wallets
	receivers := make([]GenericTxReceiver, len(sc.config.PreminesAddresses))
	for i, addr := range sc.config.PreminesAddresses {
		receivers[i] = GenericTxReceiver{
			Addr:   addr,
			Amount: big.NewInt(0),
			NativeTokens: []GenericTokenAmount{
				{
					Token: carwallet.Token{
						PolicyID: wsolMint.String(),
					},
					// Amount is in wei: splTokenTransfer converts to lamports internally.
					Amount: new(big.Int).Set(sc.config.FundAmount),
				},
			},
		}
	}

	if _, err := sc.SendTx(ctx, sc.admin.PrivateKey.String(), nil,
		receivers, sc.config.MinOperationFee.Uint64()); err != nil {
		return fmt.Errorf("send wSOL to premine wallets: %w", err)
	}

	return nil
}

func (sc *TestSolanaChain) airdropSOL(
	ctx context.Context, provider *solanawallet.Provider, addr string, amount *big.Int,
) error {
	fmt.Printf("airdropping to %s with amount %s\n", addr, amount.String())

	pubKey, err := solanawallet.PublicKeyFromAddress(addr)
	if err != nil {
		return fmt.Errorf("parse public key: %w", err)
	}

	sig, err := provider.RequestSolAirdrop(
		ctx,
		pubKey,
		amount.Uint64(),
	)
	if err != nil {
		return fmt.Errorf("request airdrop: %w", err)
	}

	if err := provider.WaitForSignature(ctx, sig, rpc.CommitmentFinalized, MaxConfirmationWaitTime); err != nil {
		return fmt.Errorf("wait for airdrop confirmation: %w", err)
	}

	return nil
}

// wrapSOL wraps native SOL into WSOL for the given owner using the spl-token wrap CLI.
func (sc *TestSolanaChain) wrapSOL(
	ctx context.Context, provider *solanawallet.Provider,
	owner *solanawallet.Wallet,
	amount *big.Int,
) error {
	if !amount.IsUint64() {
		return fmt.Errorf("wrap amount too large: %s", amount)
	}

	solAmount := LamportToSolana(amount).Uint64()
	if solAmount == 0 {
		return nil
	}

	fmt.Printf("wrapping %s with amount %s\n", owner.PublicKey.String(), amount.String())

	keypairFile, err := os.CreateTemp(os.TempDir(), "wrap-keypair-*.json")
	if err != nil {
		return fmt.Errorf("create keypair file: %w", err)
	}

	defer os.Remove(keypairFile.Name())
	defer keypairFile.Close()

	// Same format as InitContracts: JSON array of bytes [n1,n2,...] required by Solana/SPL CLI
	pkString := fmt.Sprintf("%v", []byte(owner.PrivateKey))
	pkString = strings.ReplaceAll(pkString, " ", ",")

	if _, err := keypairFile.Write([]byte(pkString)); err != nil {
		return fmt.Errorf("write keypair: %w", err)
	}

	if err := keypairFile.Sync(); err != nil {
		return fmt.Errorf("sync keypair file: %w", err)
	}

	// spl-token wrap <AMOUNT> [KEYPAIR] --url <RPC>. Amount is in SOL.
	args := []string{
		"wrap",
		strconv.FormatUint(solAmount, 10),
		keypairFile.Name(),
		urlFlag, sc.jsonRPCAddr,
		feePayerFlag, keypairFile.Name(),
	}

	var b bytes.Buffer

	if err := RunCommand(ResolveSPLTokenBinary(), args, io.MultiWriter(os.Stdout, &b)); err != nil {
		return fmt.Errorf("spl-token wrap: %w", err)
	}

	output := b.String()

	reWrapSignature := regexp.MustCompile(`Signature:\s*(\S+)`)

	wrapSignatureMatch := reWrapSignature.FindStringSubmatch(output)
	if wrapSignatureMatch == nil {
		return fmt.Errorf("wrap signature not found in output")
	}

	if err := provider.WaitForSignature(
		ctx,
		solana.MustSignatureFromBase58(wrapSignatureMatch[1]),
		rpc.CommitmentConfirmed, MaxConfirmationWaitTime); err != nil {
		return fmt.Errorf("wait for wrap confirmation: %w", err)
	}

	return nil
}

func (sc *TestSolanaChain) GenerateChainConfigs(indx int, validator *TestApexValidator) error {
	dbsPath := filepath.Join(validator.dataDirPath, BridgingDBsDir)

	args := []string{
		generateConfigsCommand, "solana-chain",
		chainIDFlag, sc.ChainID(),
		"--sol-node-url", sc.jsonRPCAddr,
		"--sol-tracked-program", sc.programID,
		"--sol-min-fee-for-bridging", sc.config.MinBridgingFee.String(),
		"--sol-min-operation-fee", sc.config.MinOperationFee.String(),
		"--sol-fee-addr-bridging-amount", sc.config.MinFeeForBriding.String(),
		outputDirFlag, validator.GetBridgingConfigsDir(),
		outputValidatorComponentsFileNameFlag, ValidatorComponentsConfigFileName,
		outputRelayerFileNameFlag, RelayerConfigFileName,
		"--relayer-data-dir", validator.GetRelayerDataDir(),
		dbsPathFlag, dbsPath,
		treasuryAddressFlag, sc.config.TreasuryAddress.String(),
		// "--sol-tracker-start-block", fmt.Sprintf("%d:%d", 300, 300), // slot:blockNum
		"--sol-confirmation-timeout", "60000", // milliseconds
		"--slot-rounding-threshold", "25",
	}

	if sc.config.DisableTrackRateLimiting {
		args = append(args, "--disable-rate-limiting")
	}

	return RunCommand(ResolveApexBridgeBinary(), args, os.Stdout)
}

func (sc *TestSolanaChain) GetAddressBalance(ctx context.Context, addr string) (map[string]*big.Int, error) {
	txProvider, err := sc.GetTxProvider()
	if err != nil {
		return nil, err
	}

	pubKey, err := solanawallet.PublicKeyFromAddress(addr)
	if err != nil {
		return nil, err
	}

	balance, err := txProvider.GetBalance(ctx, pubKey)
	if err != nil {
		return nil, err
	}

	return map[string]*big.Int{carwallet.AdaTokenName: LamportToWei(big.NewInt(int64(balance)))}, nil
}

func (sc *TestSolanaChain) GetAddressBalanceWithTokenName(
	ctx context.Context, addr string, tokenName string) (map[string]*big.Int, error) {
	pubKey, err := solanawallet.PublicKeyFromAddress(addr)
	if err != nil {
		return nil, fmt.Errorf("GetAddressBalanceWithTokenName parse address: %w", err)
	}

	mintPubKey, err := solanawallet.PublicKeyFromAddress(tokenName)
	if err != nil {
		return nil, fmt.Errorf("GetAddressBalanceWithTokenName parse mint address: %w", err)
	}

	ata, _, err := solanawallet.FindAssociatedTokenAddress(pubKey, mintPubKey)
	if err != nil {
		return nil, fmt.Errorf("GetAddressBalanceWithTokenName find associated token address: %w", err)
	}

	txProvider, err := sc.GetTxProvider()
	if err != nil {
		return nil, err
	}

	res, err := txProvider.GetTokenAccountBalance(ctx, ata)
	if err != nil {
		// Missing ATA means this wallet does not hold this token yet.
		if strings.Contains(err.Error(), "could not find account") {
			return map[string]*big.Int{tokenName: big.NewInt(0)}, nil
		}

		return map[string]*big.Int{tokenName: big.NewInt(0)}, err // return 0 so caller can still log "failed to query"
	}

	if res == nil || res.Value == nil {
		return map[string]*big.Int{tokenName: big.NewInt(0)}, nil
	}

	amountBigInt, ok := new(big.Int).SetString(res.Value.Amount, 10)
	if !ok {
		return map[string]*big.Int{tokenName: big.NewInt(0)},
			fmt.Errorf("GetAddressBalanceWithTokenName parse amount: %s", res.Value.Amount)
	}

	return map[string]*big.Int{tokenName: LamportToWei(amountBigInt)}, nil
}

func (sc *TestSolanaChain) GetAddressToBridgeTo(ctx context.Context, hasTokens bool) (string, error) {
	return sc.gatewayAddr, nil
}

func (sc *TestSolanaChain) GetAdminPrivateKey() (string, error) {
	if sc.admin == nil {
		return "", fmt.Errorf("admin private key is not set")
	}

	return sc.admin.PrivateKey.String(), nil
}

func (sc *TestSolanaChain) GetBridgingFee(
	_ context.Context,
	_ string,
	_ []carsendtx.BridgingTxReceiver,
	bridgingFee *big.Int,
	_ *big.Int,
	_ string,
) (*big.Int, error) {
	return bridgingFee, nil
}

// GetBridgingStakeAddressInfo implements ITestApexChain.
func (*TestSolanaChain) GetBridgingStakeAddressInfo(
	t *testing.T,
	ctx context.Context,
	indx uint8,
	expectError bool,
) (carwallet.QueryStakeAddressInfo, error) {
	t.Helper()

	panic("unimplemented") //nolint:gocritic
}

func (sc *TestSolanaChain) GetCardanoScriptInfo() *CardanoScriptInfo {
	panic("unimplemented") //nolint:gocritic
}

func (sc *TestSolanaChain) GetCustodialAddress() string {
	panic("unimplemented") //nolint:gocritic
}

func (*TestSolanaChain) GetExistingStakePools(t *testing.T, ctx context.Context) []string {
	t.Helper()
	panic("unimplemented") //nolint:gocritic
}

func (sc *TestSolanaChain) GetHotWalletAddresses() []string {
	return []string{sc.gatewayAddr}
}

// GetIndexer implements ITestApexChain.
func (sc *TestSolanaChain) GetIndexer() e2eindexer.TxsExecutedComponent {
	return sc.indexer
}

func (sc *TestSolanaChain) GetMintableTokens() map[uint16]string {
	return sc.config.TokensMint
}

// GetRelayerAddress implements ITestApexChain.
func (sc *TestSolanaChain) GetRelayerAddress() string {
	return sc.relayerAddr
}

// GetServerMust implements ITestApexChain.
func (sc *TestSolanaChain) GetServerMust(t *testing.T, indx int) ITestApexChainServer {
	t.Helper()

	require.True(t, sc.cluster != nil && sc.cluster.Servers != nil && len(sc.cluster.Servers) > indx)

	return sc.cluster.Servers[indx]
}

func (sc *TestSolanaChain) InitContracts(
	ctx context.Context, bridgeAdmin *crypto.ECDSAKey, bridgeURL string, chainIDsConfig string) error {
	return nil
}

func (sc *TestSolanaChain) PopulateApexSystem(t *testing.T, apexSystem *ApexSystem) error {
	t.Helper()

	apexSystem.SolanaInfo.RelayerAddress = sc.relayerAddr
	apexSystem.SolanaInfo.JSONRPCAddr = sc.jsonRPCAddr
	apexSystem.SolanaInfo.ProgramID = sc.programID

	return nil
}

func (sc *TestSolanaChain) RegisterChain(validator *TestApexValidator) error {
	return validator.RegisterChain(
		sc.ChainID(), big.NewInt(0), big.NewInt(0), ChainTypeSolana)
}

// RunChain implements ITestApexChain.
func (sc *TestSolanaChain) RunChain(t *testing.T) error {
	t.Helper()

	cluster, err := solanafw.NewSolanaTestCluster(t,
		solanafw.WithPort(sc.config.StartingPort),
		solanafw.WithWSPort(sc.config.StartingPort+1),
	)
	if err != nil {
		return err
	}

	fmt.Printf("%s chain setup done: port = %d\n", sc.config.ChainID, sc.config.StartingPort)

	sc.cluster = cluster
	sc.jsonRPCAddr = sc.cluster.Servers[0].NetworkAddress()

	return nil
}

func (sc *TestSolanaChain) CheckTxFee(ctx context.Context, txHash string) error {
	txProvider, err := sc.GetTxProvider()
	if err != nil {
		return fmt.Errorf("get tx provider: %w", err)
	}

	signature, err := solana.SignatureFromBase58(txHash)
	if err != nil {
		return fmt.Errorf("parse signature: %w", err)
	}

	tx, err := txProvider.GetTransaction(ctx, signature)
	if err != nil {
		return fmt.Errorf("get transaction: %w", err)
	}

	fmt.Println("SOLANA TX FEE: ", tx.Meta.Fee)

	return nil
}

func (sc *TestSolanaChain) SendTx(
	ctx context.Context,
	privateKey string,
	metadata []byte,
	receivers []GenericTxReceiver,
	operationFee uint64,
) (string, error) {
	wallet, err := solanawallet.NewWalletFromPrivateKey(privateKey)
	if err != nil {
		return "", err
	}

	txProvider, err := sc.GetTxProvider()
	if err != nil {
		return "", err
	}

	txSender := solsendtx.NewTxSender(txProvider, &solsendtx.ChainConfig{
		TreasuryAddress: sc.config.TreasuryAddress,
	})

	var lastSig string

	for _, receiver := range receivers {
		for _, nativeToken := range receiver.NativeTokens {
			if nativeToken.Amount == nil || nativeToken.Amount.Sign() <= 0 {
				continue
			}

			// Check sender's token balance before attempting wSOL/SPL transfer
			if _, err := sc.GetAddressBalanceWithTokenName(ctx, wallet.PublicKey.String(),
				nativeToken.PolicyID); err != nil {
				return "", fmt.Errorf("get address balance with token name: %w", err)
			}

			// Create receiver ATA in a separate confirmed transaction before transferring.
			// Combining CreateATA + Transfer in one tx fails during simulation because the runtime
			// preloads accounts before instructions run, so the destination ATA appears as "not found".
			if err := sc.ensureReceiverTokenAccount(ctx, txProvider, txSender, wallet,
				receiver.Addr, nativeToken.PolicyID); err != nil {
				return "", fmt.Errorf("ensure receiver ATA for %s mint %s: %w", receiver.Addr, nativeToken.PolicyID, err)
			}

			sig, err := splTokenTransfer(ctx, txProvider, txSender, wallet, receiver.Addr, nativeToken)
			if err != nil {
				return "", fmt.Errorf("spl token transfer to %s mint %s: %w", receiver.Addr, nativeToken.PolicyID, err)
			}

			lastSig = sig
		}

		if receiver.Amount != nil && receiver.Amount.Sign() > 0 {
			sig, err := tokenTransfer(ctx, txProvider, txSender, wallet, receiver)
			if err != nil {
				return "", fmt.Errorf("sol transfer to %s: %w", receiver.Addr, err)
			}

			lastSig = sig
		}
	}

	return lastSig, nil
}

// FundUserWithToken funds a user with an SPL token by token mode:
//   - MintableTokens: mint new supply directly to user.
//   - LockUnlockTokens: transfer from admin's pre-minted fixed supply.
func (sc *TestSolanaChain) FundUserWithToken(
	ctx context.Context,
	address string,
	amount *big.Int,
	tokenID uint16,
) error {
	if amount == nil || amount.Sign() <= 0 {
		return fmt.Errorf("amount must be greater than zero")
	}

	if tokenID == SOLTokenID {
		provider, err := sc.GetTxProvider()
		if err != nil {
			return fmt.Errorf("get tx provider: %w", err)
		}

		return sc.airdropSOL(ctx, provider, address, amount)
	}

	if tokenID == WSOLTokenID {
		provider, err := sc.GetTxProvider()
		if err != nil {
			return fmt.Errorf("get tx provider: %w", err)
		}

		err = sc.airdropSOL(ctx, provider, address, amount)
		if err != nil {
			return fmt.Errorf("airdrop SOL: %w", err)
		}

		wallet, err := solanawallet.NewWalletFromPrivateKey(address)
		if err != nil {
			return fmt.Errorf("new wallet from private key: %w", err)
		}

		return sc.wrapSOL(ctx, provider, wallet, amount)
	}

	tokenMint, ok := sc.config.TokensMint[tokenID]
	if !ok || tokenMint == "" {
		return fmt.Errorf("token with ID %d not found in configured mints", tokenID)
	}

	lamportAmount := WeiToLamport(amount)
	if !lamportAmount.IsUint64() {
		return fmt.Errorf("amount too large to fit uint64: %s", lamportAmount.String())
	}

	if _, isMintable := sc.config.MintableTokens[tokenID]; isMintable {
		provider, err := sc.GetTxProvider()
		if err != nil {
			return fmt.Errorf("get tx provider: %w", err)
		}

		txSender := solsendtx.NewTxSender(provider, &solsendtx.ChainConfig{
			TreasuryAddress: sc.config.TreasuryAddress,
		})

		// Ensure receiver ATA exists before minting to avoid AccountNotFound/AccountNotInitialized errors.
		if err := sc.ensureReceiverTokenAccount(ctx, provider, txSender, sc.admin, address, tokenMint); err != nil {
			return fmt.Errorf("ensure receiver ATA for mintable token %d: %w", tokenID, err)
		}

		receiverPubKey, err := solanawallet.PublicKeyFromAddress(address)
		if err != nil {
			return fmt.Errorf("parse receiver address: %w", err)
		}

		mintPubKey, err := solanawallet.PublicKeyFromAddress(tokenMint)
		if err != nil {
			return fmt.Errorf("parse token mint address: %w", err)
		}

		receiverATA, _, err := solanawallet.FindAssociatedTokenAddress(receiverPubKey, mintPubKey)
		if err != nil {
			return fmt.Errorf("find receiver ATA: %w", err)
		}

		adminPkFile, err := os.CreateTemp(os.TempDir(), "solana-admin-pk-*.json")
		if err != nil {
			return fmt.Errorf("create temp keypair file: %w", err)
		}

		defer os.Remove(adminPkFile.Name())
		defer adminPkFile.Close()

		pkString := fmt.Sprintf("%v", []byte(sc.admin.PrivateKey))
		pkString = strings.ReplaceAll(pkString, " ", ",")

		if _, err := adminPkFile.Write([]byte(pkString)); err != nil {
			return fmt.Errorf("write keypair file: %w", err)
		}

		if err := adminPkFile.Sync(); err != nil {
			return fmt.Errorf("sync keypair file: %w", err)
		}

		args := []string{
			mintName, tokenMint, lamportAmount.String(), receiverATA.String(),
			urlFlag, sc.jsonRPCAddr,
			feePayerFlag, adminPkFile.Name(),
			ownerFlag, adminPkFile.Name(),
		}
		if _, err := sc.runSPLTokenCommandAndWait(ctx, provider, args...); err != nil {
			return fmt.Errorf("mint token %d to %s: %w", tokenID, address, err)
		}

		fmt.Printf("minted token %d (mint %s) amount %s to %s\n", tokenID, tokenMint, lamportAmount.String(), address)

		return nil
	}

	if _, isLockUnlock := sc.config.LockUnlockTokens[tokenID]; isLockUnlock {
		_, err := sc.SendTx(
			ctx,
			sc.admin.PrivateKey.String(),
			nil,
			[]GenericTxReceiver{
				{
					Addr:   address,
					Amount: big.NewInt(0),
					NativeTokens: []GenericTokenAmount{
						{
							Token: carwallet.Token{
								PolicyID: tokenMint,
							},
							Amount: amount,
						},
					},
				},
			},
			0,
		)
		if err != nil {
			return fmt.Errorf("transfer lock/unlock token %d to %s: %w", tokenID, address, err)
		}

		fmt.Printf("transferred lock/unlock token %d (mint %s) amount %s to %s\n",
			tokenID, tokenMint, lamportAmount.String(), address)

		return nil
	}

	return fmt.Errorf("token with ID %d is neither mintable nor lock/unlock", tokenID)
}

// ensureReceiverTokenAccount creates the receiver's Associated Token Account for the given mint if it does not exist.
// This fixes "AccountNotFound" when sending wSOL (or any SPL token) to a wallet that has never held that token.
func (sc *TestSolanaChain) ensureReceiverTokenAccount(
	ctx context.Context,
	txProvider *solanawallet.Provider,
	txSender *solsendtx.TxSender,
	senderWallet *solanawallet.Wallet,
	receiverAddr, mintAddress string,
) error {
	receiverPubKey, err := solanawallet.PublicKeyFromAddress(receiverAddr)
	if err != nil {
		return fmt.Errorf("receiver address: %w", err)
	}

	mintPubKey, err := solanawallet.PublicKeyFromAddress(mintAddress)
	if err != nil {
		return fmt.Errorf("mint address: %w", err)
	}

	receiverAta, _, err := solanawallet.FindAssociatedTokenAddress(receiverPubKey, mintPubKey)
	if err != nil {
		return fmt.Errorf("receiver ATA: %w", err)
	}

	// Check if account already exists: Solana returns {Value: null} with no error when account doesn't exist
	info, err := txProvider.GetAccountInfo(ctx, receiverAta)
	if err == nil && info != nil && info.Value != nil {
		return nil // already exists
	}

	fmt.Printf("creating receiver ATA for %s with mint %s\n", receiverAddr, mintAddress)

	txDto := solsendtx.CreateInstructionDto{
		SenderPublicKey:   senderWallet.PublicKey.String(),
		ReceiverPublicKey: receiverAddr,
		MintTokenAddress:  mintAddress,
	}

	recentBlockhash, err := txProvider.GetLatestBlockhash(ctx)
	if err != nil {
		return err
	}

	tx, err := txSender.CreateTx(
		ctx,
		senderWallet.PublicKey,
		solsendtx.InstructionCreateInstruction,
		recentBlockhash,
		txDto,
	)
	if err != nil {
		return fmt.Errorf("create instruction: %w", err)
	}

	_, err = tx.Sign(func(key solana.PublicKey) *solana.PrivateKey {
		return &senderWallet.PrivateKey
	})
	if err != nil {
		return fmt.Errorf("sign instruction: %w", err)
	}

	sig, err := txSender.SendTx(ctx, tx)
	if err != nil {
		return fmt.Errorf("send create instruction: %w", err)
	}

	fmt.Printf("created receiver ATA for %s with mint %s: %s\n", receiverAddr, mintAddress, sig.String())

	if err := txProvider.WaitForSignature(ctx, *sig, rpc.CommitmentConfirmed, MaxConfirmationWaitTime); err != nil {
		return fmt.Errorf("wait for create instruction confirmation: %w", err)
	}

	return nil
}

func splTokenTransfer(
	ctx context.Context,
	txProvider *solanawallet.Provider,
	txSender *solsendtx.TxSender,
	wallet *solanawallet.Wallet,
	receiverAddr string,
	nativeToken GenericTokenAmount,
) (string, error) {
	if nativeToken.Amount == nil || nativeToken.Amount.Sign() <= 0 {
		return "", nil
	}

	lamportAmount := WeiToLamport(nativeToken.Amount)
	if !lamportAmount.IsUint64() {
		return "", fmt.Errorf("spl token amount too large: %s", lamportAmount.String())
	}

	txDto := solsendtx.SPLTransferDto{
		SenderPublicKey:   wallet.PublicKey.String(),
		ReceiverPublicKey: receiverAddr,
		Amount:            lamportAmount.Uint64(),
		MintTokenAddress:  nativeToken.PolicyID,
		TokenDecimals:     solana.SolDecimals,
	}

	recentBlockhash, err := txProvider.GetLatestBlockhash(ctx)
	if err != nil {
		return "", err
	}

	tx, err := txSender.CreateTx(ctx, wallet.PublicKey, solsendtx.InstructionTypeSPLTransfer, recentBlockhash, txDto)
	if err != nil {
		return "", err
	}

	_, err = tx.Sign(func(key solana.PublicKey) *solana.PrivateKey {
		return &wallet.PrivateKey
	})
	if err != nil {
		return "", fmt.Errorf("sign instruction: %w", err)
	}

	sig, err := txSender.SendTx(ctx, tx)
	if err != nil {
		return "", err
	}

	err = txProvider.WaitForSignature(ctx, *sig, rpc.CommitmentConfirmed, MaxConfirmationWaitTime)
	if err != nil {
		return "", fmt.Errorf("wait for token transfer confirmation: %w", err)
	}

	return sig.String(), nil
}

func tokenTransfer(
	ctx context.Context,
	txProvider *solanawallet.Provider,
	txSender *solsendtx.TxSender,
	wallet *solanawallet.Wallet,
	receiver GenericTxReceiver,
) (string, error) {
	if receiver.Amount == nil || receiver.Amount.Cmp(big.NewInt(0)) == 0 {
		return "", nil
	}

	txDto := solsendtx.SOLTransferDto{
		SenderPublicKey:   wallet.PublicKey.String(),
		ReceiverPublicKey: receiver.Addr,
		Amount:            WeiToLamport(receiver.Amount).Uint64(),
	}

	recentBlockhash, err := txProvider.GetLatestBlockhash(ctx)
	if err != nil {
		return "", err
	}

	tx, err := txSender.CreateTx(ctx, wallet.PublicKey, solsendtx.InstructionTypeSOLTransfer, recentBlockhash, txDto)
	if err != nil {
		return "", err
	}

	_, err = tx.Sign(func(key solana.PublicKey) *solana.PrivateKey {
		return &wallet.PrivateKey
	})
	if err != nil {
		return "", fmt.Errorf("sign instruction: %w", err)
	}

	sig, err := txSender.SendTx(ctx, tx)
	if err != nil {
		return "", err
	}

	err = txProvider.WaitForSignature(ctx, *sig, rpc.CommitmentConfirmed, MaxConfirmationWaitTime)
	if err != nil {
		return "", fmt.Errorf("wait for sol transfer confirmation: %w", err)
	}

	return sig.String(), nil
}

func (sc *TestSolanaChain) GetProgramVersion(ctx context.Context) (string, error) {
	txProvider, err := sc.GetTxProvider()
	if err != nil {
		return "", fmt.Errorf("get tx provider: %w", err)
	}

	txSender := solsendtx.NewTxSender(txProvider, &solsendtx.ChainConfig{
		TreasuryAddress: sc.config.TreasuryAddress,
	})

	programConfig, err := txSender.GetProgramConfig(ctx, solana.MustPublicKeyFromBase58(sc.programID))
	if err != nil {
		return "", fmt.Errorf("get program config: %w", err)
	}

	fmt.Println("program config: ", programConfig)

	return programConfig.VersionString, nil
}

// TempSolanaKeypairFile writes key with writeSolanaKeypairFile and returns a cleanup that
// removes the file.
func TempSolanaKeypairFile(key solana.PrivateKey) (string, func(), error) {
	path, err := writeSolanaKeypairFile(key)
	if err != nil {
		return "", nil, fmt.Errorf("write keypair file: %w", err)
	}

	return path, func() { _ = os.Remove(path) }, nil
}

// GetAdminWallet returns the key the chain's admin commands currently sign with.
func (sc *TestSolanaChain) GetAdminWallet() *solanawallet.Wallet {
	return sc.admin
}

// GetUpgradeAuthorityWallet returns the key the chain's program upgrades currently sign with.
func (sc *TestSolanaChain) GetUpgradeAuthorityWallet() *solanawallet.Wallet {
	return sc.upgradeAuthority
}

// FundAddress airdrops lamports to addr and waits for finalization.
func (sc *TestSolanaChain) FundAddress(ctx context.Context, addr string, lamports *big.Int) error {
	provider, err := sc.GetTxProvider()
	if err != nil {
		return err
	}

	return sc.airdropSOL(ctx, provider, addr, lamports)
}

// GetAuthorities returns the bridge admin stored on ProgramConfig and on FeeConfig.
func (sc *TestSolanaChain) GetAuthorities(
	ctx context.Context,
) (programConfigAuthority solana.PublicKey, feeConfigAuthority solana.PublicKey, err error) {
	provider, err := sc.GetTxProvider()
	if err != nil {
		return solana.PublicKey{}, solana.PublicKey{}, err
	}

	programID := solana.MustPublicKeyFromBase58(sc.programID)

	programConfig, err := solsendtx.NewTxSender(provider, nil).GetProgramConfig(ctx, programID)
	if err != nil {
		return solana.PublicKey{}, solana.PublicKey{}, fmt.Errorf("get program config: %w", err)
	}

	feeConfigPDA, _, err := solana.FindProgramAddress([][]byte{skyline_program.FEE_CONFIG_SEED}, programID)
	if err != nil {
		return solana.PublicKey{}, solana.PublicKey{}, fmt.Errorf("derive fee config PDA: %w", err)
	}

	info, err := provider.GetAccountInfo(ctx, feeConfigPDA)
	if err != nil {
		return solana.PublicKey{}, solana.PublicKey{}, fmt.Errorf("get fee config account: %w", err)
	}

	if info == nil || info.Value == nil || info.Value.Data == nil {
		return solana.PublicKey{}, solana.PublicKey{}, fmt.Errorf("fee config account not found at %s", feeConfigPDA)
	}

	feeConfig, err := skyline_program.ParseAccount_FeeConfig(info.Value.Data.GetBinary())
	if err != nil {
		return solana.PublicKey{}, solana.PublicKey{}, fmt.Errorf("decode fee config: %w", err)
	}

	return programConfig.Authority, feeConfig.Authority, nil
}

// GetUpgradeAuthority reads the BPF loader upgrade authority from the program's ProgramData
// account (tag u32, slot u64, Option<Pubkey>).
func (sc *TestSolanaChain) GetUpgradeAuthority(ctx context.Context) (solana.PublicKey, error) {
	const (
		programDataTag        = 3
		upgradeAuthorityStart = 4 + 8 + 1
	)

	provider, err := sc.GetTxProvider()
	if err != nil {
		return solana.PublicKey{}, err
	}

	programDataAddr, _, err := solana.FindProgramAddress(
		[][]byte{solana.MustPublicKeyFromBase58(sc.programID).Bytes()}, solana.BPFLoaderUpgradeableProgramID)
	if err != nil {
		return solana.PublicKey{}, fmt.Errorf("derive program data address: %w", err)
	}

	info, err := provider.GetAccountInfo(ctx, programDataAddr)
	if err != nil {
		return solana.PublicKey{}, fmt.Errorf("get program data account: %w", err)
	}

	if info == nil || info.Value == nil || info.Value.Data == nil {
		return solana.PublicKey{}, fmt.Errorf("program data account not found at %s", programDataAddr)
	}

	data := info.Value.Data.GetBinary()
	if len(data) < upgradeAuthorityStart+solana.PublicKeyLength {
		return solana.PublicKey{}, fmt.Errorf("program data account too short: %d bytes", len(data))
	}

	if data[0] != programDataTag || data[upgradeAuthorityStart-1] != 1 {
		return solana.PublicKey{}, fmt.Errorf("program %s has no upgrade authority", sc.programID)
	}

	return solana.PublicKeyFromBytes(data[upgradeAuthorityStart : upgradeAuthorityStart+solana.PublicKeyLength]), nil
}

// UpgradeProgram deploys the latest program build with the chain's current admin and upgrade
// authority keys.
func (sc *TestSolanaChain) UpgradeProgram(ctx context.Context) error {
	return sc.UpgradeProgramWithKeys(ctx, sc.admin, sc.upgradeAuthority)
}

// UpgradeProgramWithKeys deploys the latest program build. admin pays the fees and signs
// update_program_version; upgradeAuthority signs the BPF loader upgrade.
func (sc *TestSolanaChain) UpgradeProgramWithKeys(
	ctx context.Context, admin, upgradeAuthority *solanawallet.Wallet,
) error {
	adminKeyPath, cleanupAdminKey, err := TempSolanaKeypairFile(admin.PrivateKey)
	if err != nil {
		return fmt.Errorf("admin key: %w", err)
	}

	defer cleanupAdminKey()

	upgradeAuthorityKeyPath, cleanupUpgradeAuthorityKey, err := TempSolanaKeypairFile(upgradeAuthority.PrivateKey)
	if err != nil {
		return fmt.Errorf("upgrade authority key: %w", err)
	}

	defer cleanupUpgradeAuthorityKey()

	params := []string{
		deploySolanaCommand,
		"upgrade-program",
		urlFlag, sc.jsonRPCAddr,
		feePayerFlag, adminKeyPath,
		upgradeAuthorityKeyFlag, upgradeAuthorityKeyPath,
		"--build-path", filepath.Join("..", "..", solanaProgramDir, solanaProgramBuildPath),
		programIDFlag, sc.programID,
		"--upgrade-program-version", SolanaProgramUpgradeVersion,
		adminKeyFlag, adminKeyPath,
		confirmationTimeoutSecondsFlag, strconv.Itoa(int(MaxConfirmationWaitTime.Seconds())),
		commitmentFlag, ConfirmationStrategyFinalized,
	}

	return RunCommand(ResolveApexBridgeBinary(), params, os.Stdout)
}

// SetAuthority rotates the bridge admin (FeeConfig and ProgramConfig authority) from admin to
// newAdmin with the apex-bridge set-authority command; both keys sign. On success newAdmin
// becomes the key the chain's admin commands sign with.
func (sc *TestSolanaChain) SetAuthority(ctx context.Context, admin, newAdmin *solanawallet.Wallet) error {
	adminKeyPath, cleanupAdminKey, err := TempSolanaKeypairFile(admin.PrivateKey)
	if err != nil {
		return fmt.Errorf("admin key: %w", err)
	}

	defer cleanupAdminKey()

	newAdminKeyPath, cleanupNewAdminKey, err := TempSolanaKeypairFile(newAdmin.PrivateKey)
	if err != nil {
		return fmt.Errorf("new admin key: %w", err)
	}

	defer cleanupNewAdminKey()

	params := []string{
		deploySolanaCommand,
		"set-authority",
		urlFlag, sc.jsonRPCAddr,
		programIDFlag, sc.programID,
		adminKeyFlag, adminKeyPath,
		"--new-authority", newAdmin.PublicKey.String(),
		"--new-authority-key", newAdminKeyPath,
		confirmationTimeoutSecondsFlag, strconv.Itoa(int(MaxConfirmationWaitTime.Seconds())),
	}

	if err := RunCommand(ResolveApexBridgeBinary(), params, os.Stdout); err != nil {
		return err
	}

	sc.admin = newAdmin

	return nil
}

// SetUpgradeAuthority moves the program's BPF loader upgrade authority from current to
// newAuthority with the apex-bridge set-upgrade-authority command; both keys sign and current
// pays the fee. On success newAuthority becomes the key the chain's upgrades sign with.
func (sc *TestSolanaChain) SetUpgradeAuthority(
	ctx context.Context, current, newAuthority *solanawallet.Wallet,
) error {
	currentKeyPath, cleanupCurrentKey, err := TempSolanaKeypairFile(current.PrivateKey)
	if err != nil {
		return fmt.Errorf("current upgrade authority key: %w", err)
	}

	defer cleanupCurrentKey()

	newKeyPath, cleanupNewKey, err := TempSolanaKeypairFile(newAuthority.PrivateKey)
	if err != nil {
		return fmt.Errorf("new upgrade authority key: %w", err)
	}

	defer cleanupNewKey()

	params := []string{
		deploySolanaCommand,
		"set-upgrade-authority",
		urlFlag, sc.jsonRPCAddr,
		programIDFlag, sc.programID,
		upgradeAuthorityKeyFlag, currentKeyPath,
		"--new-upgrade-authority-key", newKeyPath,
		commitmentFlag, ConfirmationStrategyFinalized,
	}

	if err := RunCommand(ResolveApexBridgeBinary(), params, os.Stdout); err != nil {
		return err
	}

	sc.upgradeAuthority = newAuthority

	return nil
}

// SetAuthorityTxParams describes a set_authority transaction built without the SDK and CLI
// client-side checks, so the program's own validation is what accepts or rejects it.
type SetAuthorityTxParams struct {
	// Authority signs as the current authority and pays the fee.
	Authority *solanawallet.Wallet
	// NewAuthority is the instruction argument.
	NewAuthority solana.PublicKey
	// NewAuthoritySigner is passed as the new_authority_signer account.
	NewAuthoritySigner *solanawallet.Wallet
	// SkipNewAuthoritySignature passes new_authority_signer as a non-signer account.
	SkipNewAuthoritySignature bool
}

// SendSetAuthorityTx submits a raw set_authority instruction with preflight on and waits for
// finalization; a program error comes back in the returned error with its logs.
func (sc *TestSolanaChain) SendSetAuthorityTx(ctx context.Context, params SetAuthorityTxParams) error {
	provider, err := sc.GetTxProvider()
	if err != nil {
		return err
	}

	programID := solana.MustPublicKeyFromBase58(sc.programID)

	feeConfigPDA, _, err := solana.FindProgramAddress([][]byte{skyline_program.FEE_CONFIG_SEED}, programID)
	if err != nil {
		return fmt.Errorf("derive fee config PDA: %w", err)
	}

	programConfigPDA, _, err := solana.FindProgramAddress([][]byte{skyline_program.PROGRAM_CONFIG_SEED}, programID)
	if err != nil {
		return fmt.Errorf("derive program config PDA: %w", err)
	}

	ix, err := skyline_program.NewSetAuthorityInstruction(
		params.NewAuthority,
		params.Authority.PublicKey,
		feeConfigPDA,
		programConfigPDA,
		params.NewAuthoritySigner.PublicKey,
	)
	if err != nil {
		return fmt.Errorf("build set authority instruction: %w", err)
	}

	data, err := ix.Data()
	if err != nil {
		return fmt.Errorf("set authority instruction data: %w", err)
	}

	accounts := ix.Accounts()
	accounts[3].IsSigner = !params.SkipNewAuthoritySignature

	blockhash, err := provider.GetLatestBlockhash(ctx)
	if err != nil {
		return fmt.Errorf("get latest blockhash: %w", err)
	}

	tx, err := solana.NewTransaction(
		[]solana.Instruction{solana.NewInstruction(programID, accounts, data)},
		blockhash,
		solana.TransactionPayer(params.Authority.PublicKey),
	)
	if err != nil {
		return fmt.Errorf("build transaction: %w", err)
	}

	signers := map[solana.PublicKey]*solana.PrivateKey{
		params.Authority.PublicKey: &params.Authority.PrivateKey,
	}

	if !params.SkipNewAuthoritySignature {
		signers[params.NewAuthoritySigner.PublicKey] = &params.NewAuthoritySigner.PrivateKey
	}

	if _, err := tx.Sign(func(key solana.PublicKey) *solana.PrivateKey {
		return signers[key]
	}); err != nil {
		return fmt.Errorf("sign transaction: %w", err)
	}

	sig, err := provider.SendTransaction(ctx, tx)
	if err != nil {
		return fmt.Errorf("send set authority tx: %w", err)
	}

	return provider.WaitForSignature(ctx, sig, rpc.CommitmentFinalized, MaxConfirmationWaitTime)
}

type UpdateFeeConfigDto struct {
	MinOperationFee *big.Int
	BridgeFee       *big.Int
	UpdateTreasury  bool
	TreasuryAddress string
}

func (sc *TestSolanaChain) UpdateFeeConfig(ctx context.Context, feeConfig UpdateFeeConfigDto) error {
	return sc.UpdateFeeConfigWithAdmin(ctx, sc.admin, feeConfig)
}

// UpdateFeeConfigWithAdmin runs update-fee-config signed by admin.
func (sc *TestSolanaChain) UpdateFeeConfigWithAdmin(
	ctx context.Context, admin *solanawallet.Wallet, feeConfig UpdateFeeConfigDto,
) error {
	adminKeyPath, cleanupAdminKey, err := TempSolanaKeypairFile(admin.PrivateKey)
	if err != nil {
		return fmt.Errorf("admin key: %w", err)
	}

	defer cleanupAdminKey()

	params := []string{
		deploySolanaCommand,
		"update-fee-config",
		urlFlag, sc.jsonRPCAddr,
		adminKeyFlag, adminKeyPath,
		programIDFlag, sc.programID,
		minOperationFeeFlag, strconv.Itoa(int(feeConfig.MinOperationFee.Uint64())),
		minFeeForBridgingFlag, strconv.Itoa(int(feeConfig.BridgeFee.Uint64())),
		confirmationTimeoutSecondsFlag, strconv.Itoa(int(MaxConfirmationWaitTime.Seconds())),
	}

	if feeConfig.UpdateTreasury {
		params = append(params, "--update-treasury", trueValue)
		params = append(params, "--new-treasury-address", feeConfig.TreasuryAddress)
	}

	var b bytes.Buffer

	err = RunCommand(ResolveApexBridgeBinary(), params, io.MultiWriter(os.Stdout, &b))
	if err != nil {
		return err
	}

	sc.config.MinBridgingFee = feeConfig.BridgeFee
	sc.config.MinOperationFee = feeConfig.MinOperationFee

	if feeConfig.UpdateTreasury {
		sc.config.TreasuryAddress = solana.MustPublicKeyFromBase58(feeConfig.TreasuryAddress)
	}

	return nil
}

func (sc *TestSolanaChain) UpdateMinBridgingAmount(
	ctx context.Context,
	tokenID uint16,
	minBridgingAmount *big.Int,
) error {
	return sc.UpdateMinBridgingAmountWithAdmin(ctx, sc.admin, tokenID, minBridgingAmount)
}

// UpdateMinBridgingAmountWithAdmin runs update-min-bridging-amount signed by admin.
func (sc *TestSolanaChain) UpdateMinBridgingAmountWithAdmin(
	ctx context.Context,
	admin *solanawallet.Wallet,
	tokenID uint16,
	minBridgingAmount *big.Int,
) error {
	adminKeyPath, cleanupAdminKey, err := TempSolanaKeypairFile(admin.PrivateKey)
	if err != nil {
		return fmt.Errorf("admin key: %w", err)
	}

	defer cleanupAdminKey()

	params := []string{
		deploySolanaCommand,
		"update-min-bridging-amount",
		urlFlag, sc.jsonRPCAddr,
		adminKeyFlag, adminKeyPath,
		programIDFlag, sc.programID,
		tokenIDFlag, strconv.Itoa(int(tokenID)),
		minBridgingAmountFlag, strconv.Itoa(int(minBridgingAmount.Uint64())),
		confirmationTimeoutSecondsFlag, strconv.Itoa(int(MaxConfirmationWaitTime.Seconds())),
	}

	var b bytes.Buffer

	err = RunCommand(ResolveApexBridgeBinary(), params, io.MultiWriter(os.Stdout, &b))
	if err != nil {
		return err
	}

	sc.config.MinTokenBridgingAmount = minBridgingAmount

	return nil
}

func (sc *TestSolanaChain) SetCustodialNFT(token carwallet.Token) {
	panic("unimplemented") //nolint:gocritic
}

func (sc *TestSolanaChain) Stop() error {
	if sc.cluster != nil {
		return sc.cluster.Stop()
	}

	return nil
}

func (sc *TestSolanaChain) UpdateTxSendChainConfiguration(_ map[string]carsendtx.ChainConfig) {
}
