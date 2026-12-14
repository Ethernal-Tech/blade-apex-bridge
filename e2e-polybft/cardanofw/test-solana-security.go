package cardanofw

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"github.com/0xPolygon/polygon-edge/consensus/polybft/contractsapi"
	"github.com/0xPolygon/polygon-edge/contracts"
	"github.com/0xPolygon/polygon-edge/txrelayer"
	"github.com/0xPolygon/polygon-edge/types"
	solcommon "github.com/Ethernal-Tech/solana-infrastructure/common"
	solsendtx "github.com/Ethernal-Tech/solana-infrastructure/sendtx"
	solanawallet "github.com/Ethernal-Tech/solana-infrastructure/wallet"
	"github.com/gagliardetto/solana-go"
	"github.com/gagliardetto/solana-go/rpc"
)

const (
	// Bridge contract batch status of a signed batch not yet executed or failed (ConstantsLib).
	BatchStatusInProgress uint8 = 1
	// Bridge contract batch status of a batch the oracles declared failed (ConstantsLib).
	BatchStatusFailed uint8 = 3

	securityTestComputeUnitLimit uint32 = 1_400_000
)

// ConfirmedBatch is the part of the Bridge contract's IBridgeStructs.ConfirmedBatch a Solana relayer needs.
type ConfirmedBatch struct {
	ID             uint64
	RawTransaction []byte
	Signatures     [][]byte
}

// callBridge calls a view method of the Bridge contract on the blade chain and returns its decoded outputs.
func (a *ApexSystem) callBridge(method string, args ...any) (map[string]any, error) {
	return a.callContract(contracts.Bridge, contractsapi.ApexBridgeContracts.Bridge, method, args...)
}

// GetChainTokenQuantity returns the native token quantity the bridge holds for the chain (Admin contract),
// which a confirmed hot wallet increment claim raises by its amount.
func (a *ApexSystem) GetChainTokenQuantity(chainID ChainID) (*big.Int, error) {
	outputs, err := a.callContract(contracts.ApexBridgeAdmin, contractsapi.ApexBridgeContracts.Admin,
		"getChainTokenQuantity", ChainIDToInt(chainID))
	if err != nil {
		return nil, err
	}

	quantity, ok := outputs["0"].(*big.Int)
	if !ok {
		return nil, fmt.Errorf("unexpected chain token quantity type %T", outputs["0"])
	}

	return quantity, nil
}

// callContract calls a view method of a contract on the blade chain and returns its decoded outputs.
func (a *ApexSystem) callContract(
	to types.Address, artifact *contracts.Artifact, method string, args ...any,
) (map[string]any, error) {
	fn := artifact.Abi.GetMethod(method)
	if fn == nil {
		return nil, fmt.Errorf("method %s not found in ABI", method)
	}

	input, err := fn.Encode(args)
	if err != nil {
		return nil, fmt.Errorf("encode %s: %w", method, err)
	}

	relayer, err := txrelayer.NewTxRelayer(txrelayer.WithClient(a.BridgeCluster.Servers[0].JSONRPC()))
	if err != nil {
		return nil, fmt.Errorf("create tx relayer: %w", err)
	}

	response, err := relayer.Call(types.ZeroAddress, to, input)
	if err != nil {
		return nil, fmt.Errorf("call %s: %w", method, err)
	}

	raw, err := hex.DecodeString(strings.TrimPrefix(response, "0x"))
	if err != nil {
		return nil, fmt.Errorf("decode %s response: %w", method, err)
	}

	decoded, err := fn.Outputs.Decode(raw)
	if err != nil {
		return nil, fmt.Errorf("decode %s outputs: %w", method, err)
	}

	outputs, ok := decoded.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("unexpected %s outputs type %T", method, decoded)
	}

	return outputs, nil
}

// GetConfirmedBatch returns the last confirmed (validator-signed) batch for the destination chain, as the
// relayer reads it. ID is 0 when there is none yet.
func (a *ApexSystem) GetConfirmedBatch(chainID ChainID) (*ConfirmedBatch, error) {
	outputs, err := a.callBridge("getConfirmedBatch", ChainIDToInt(chainID))
	if err != nil {
		return nil, err
	}

	batch, ok := outputs["_batch"].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("unexpected getConfirmedBatch output %T", outputs["_batch"])
	}

	id, ok := batch["id"].(uint64)
	if !ok {
		return nil, fmt.Errorf("unexpected batch id type %T", batch["id"])
	}

	rawTx, ok := batch["rawTransaction"].([]byte)
	if !ok {
		return nil, fmt.Errorf("unexpected rawTransaction type %T", batch["rawTransaction"])
	}

	signatures, ok := batch["signatures"].([][]byte)
	if !ok {
		return nil, fmt.Errorf("unexpected signatures type %T", batch["signatures"])
	}

	return &ConfirmedBatch{ID: id, RawTransaction: rawTx, Signatures: signatures}, nil
}

// GetBatchStatus returns the Bridge contract status of a batch (BatchStatus* constants).
func (a *ApexSystem) GetBatchStatus(chainID ChainID, batchID uint64) (uint8, error) {
	outputs, err := a.callBridge("getBatchStatusAndTransactions", ChainIDToInt(chainID), batchID)
	if err != nil {
		return 0, err
	}

	status, ok := outputs["status"].(uint8)
	if !ok {
		return 0, fmt.Errorf("unexpected batch status type %T", outputs["status"])
	}

	return status, nil
}

// GetSolanaValidatorKeys returns the validators' Solana public keys registered on the Bridge contract.
func (a *ApexSystem) GetSolanaValidatorKeys(chainID ChainID) ([]solana.PublicKey, error) {
	outputs, err := a.callBridge("getValidatorsChainData", ChainIDToInt(chainID))
	if err != nil {
		return nil, err
	}

	entries, ok := outputs["0"].([]map[string]any)
	if !ok {
		return nil, fmt.Errorf("unexpected validators chain data type %T", outputs["0"])
	}

	keys := make([]solana.PublicKey, 0, len(entries))

	for _, entry := range entries {
		key, ok := entry["key"].([4]*big.Int)
		if !ok {
			return nil, fmt.Errorf("unexpected validator key type %T", entry["key"])
		}

		raw := make([]byte, solana.PublicKeyLength)
		key[0].FillBytes(raw)

		keys = append(keys, solana.PublicKeyFromBytes(raw))
	}

	return keys, nil
}

// WaitForConfirmedBatch polls the Bridge contract until it holds a confirmed batch for the destination chain
// with an id greater than afterID that pays the given Solana receiver, and returns it with its decoded
// payload.
func (a *ApexSystem) WaitForConfirmedBatch(
	ctx context.Context, chainID ChainID, afterID uint64, receiver solana.PublicKey, timeout time.Duration,
) (*ConfirmedBatch, *solsendtx.SolanaPayload, error) {
	deadline := time.After(timeout)

	for {
		batch, err := a.GetConfirmedBatch(chainID)
		if err != nil {
			return nil, nil, err
		}

		if batch.ID > afterID && len(batch.RawTransaction) > 0 {
			var payload solsendtx.SolanaPayload
			if err := payload.Unmarshal(batch.RawTransaction); err != nil {
				return nil, nil, fmt.Errorf("unmarshal batch %d payload: %w", batch.ID, err)
			}

			for _, r := range payload.Receivers {
				if solana.PublicKeyFromBytes(r.Address[:]).Equals(receiver) {
					return batch, &payload, nil
				}
			}
		}

		select {
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		case <-deadline:
			return nil, nil, fmt.Errorf("no confirmed batch after %d paying %s", afterID, receiver)
		case <-time.After(time.Second):
		}
	}
}

// SolanaSignaturePairs matches the batch signatures to the validators' keys, as the relayer does.
func SolanaSignaturePairs(
	validatorKeys []solana.PublicKey, signatures [][]byte, payload []byte,
) map[solana.PublicKey]solana.Signature {
	pairs := make(map[solana.PublicKey]solana.Signature)

	for _, raw := range signatures {
		signature := solana.SignatureFromBytes(raw)

		for _, key := range validatorKeys {
			if signature.Verify(key, payload) {
				pairs[key] = signature

				break
			}
		}
	}

	return pairs
}

// BatchInstructions returns the relayer's instructions for executing the validator-signed batch with payer
// as the fee payer: the ed25519 verify of the batch signatures and the skyline bridge_transaction.
func (sc *TestSolanaChain) BatchInstructions(
	ctx context.Context,
	payer solana.PublicKey,
	batch *ConfirmedBatch,
	payload *solsendtx.SolanaPayload,
	signaturePairs map[solana.PublicKey]solana.Signature,
) (solana.Instruction, solana.Instruction, error) {
	txSender, err := sc.newTxSender()
	if err != nil {
		return nil, nil, err
	}

	programID := solana.MustPublicKeyFromBase58(sc.programID)

	batchTx, err := txSender.CreateTx(ctx, payer, solsendtx.InstructionTypeBridgeTransaction,
		solana.HashFromBytes(payload.Blockhash[:]),
		solsendtx.BridgeTransactionDto{
			Ctx:            ctx,
			ProgramID:      programID,
			SenderAddr:     payer.String(),
			Receivers:      payload.Receivers,
			SignaturePairs: signaturePairs,
			PayloadBytes:   batch.RawTransaction,
		})
	if err != nil {
		return nil, nil, fmt.Errorf("create batch transaction: %w", err)
	}

	batchIxs, err := resolveInstructions(batchTx)
	if err != nil {
		return nil, nil, fmt.Errorf("resolve batch instructions: %w", err)
	}

	ed25519Ix, err := findInstruction(batchIxs, solsendtx.Ed25519ProgramID)
	if err != nil {
		return nil, nil, err
	}

	bridgeTxIx, err := findInstruction(batchIxs, programID)
	if err != nil {
		return nil, nil, err
	}

	return ed25519Ix, bridgeTxIx, nil
}

// BridgeRequestInstruction returns the skyline bridge_request instruction described by params.
func (sc *TestSolanaChain) BridgeRequestInstruction(params BridgingRequestParams) (solana.Instruction, error) {
	txProvider, err := sc.GetTxProvider()
	if err != nil {
		return nil, err
	}

	txSender, err := sc.newTxSender()
	if err != nil {
		return nil, err
	}

	requestTx, _, err := sc.createBridgingRequestTx(params, txProvider, txSender)
	if err != nil {
		return nil, fmt.Errorf("create bridge request transaction: %w", err)
	}

	requestIxs, err := resolveInstructions(requestTx)
	if err != nil {
		return nil, fmt.Errorf("resolve bridge request instructions: %w", err)
	}

	return findInstruction(requestIxs, solana.MustPublicKeyFromBase58(sc.programID))
}

// HotWalletIncrementInstruction returns the skyline hot_wallet_increment instruction that moves
// amountLamports wSOL from the wallet's wSOL account into the bridge vault.
func (sc *TestSolanaChain) HotWalletIncrementInstruction(
	ctx context.Context, privKey string, amountLamports uint64,
) (solana.Instruction, error) {
	txProvider, err := sc.GetTxProvider()
	if err != nil {
		return nil, err
	}

	txSender, err := sc.newTxSender()
	if err != nil {
		return nil, err
	}

	wallet, err := solanawallet.NewWalletFromPrivateKey(privKey)
	if err != nil {
		return nil, err
	}

	blockhash, err := txProvider.GetLatestBlockhash(ctx)
	if err != nil {
		return nil, err
	}

	programID := solana.MustPublicKeyFromBase58(sc.programID)

	incrementTx, err := txSender.CreateTx(ctx, wallet.PublicKey, solsendtx.InstructionTypeHotWalletIncrement, blockhash,
		solsendtx.HotWalletIncrementDto{
			ProgramID:  programID,
			SenderAddr: wallet.PublicKey.String(),
			TokenMint:  WSOLMintAddress,
			Amount:     amountLamports,
		})
	if err != nil {
		return nil, fmt.Errorf("create hot wallet increment transaction: %w", err)
	}

	incrementIxs, err := resolveInstructions(incrementTx)
	if err != nil {
		return nil, fmt.Errorf("resolve hot wallet increment instructions: %w", err)
	}

	return findInstruction(incrementIxs, programID)
}

func (sc *TestSolanaChain) newTxSender() (*solsendtx.TxSender, error) {
	txProvider, err := sc.GetTxProvider()
	if err != nil {
		return nil, err
	}

	return solsendtx.NewTxSender(txProvider, &solsendtx.ChainConfig{
		TreasuryAddress: sc.config.TreasuryAddress,
	}), nil
}

// sendV1Transaction signs the instructions with the wallet as the only signer and fee payer and sends them
// as one v1 transaction (4096-byte limit, so the larger combinations fit). With skipPreflight the
// transaction lands on chain even if it fails.
func (sc *TestSolanaChain) sendV1Transaction(
	ctx context.Context,
	wallet *solanawallet.Wallet,
	blockhash solana.Hash,
	skipPreflight bool,
	instructions ...solana.Instruction,
) (solana.Signature, error) {
	v1Config := solana.TransactionConfig{}.
		WithComputeUnitLimit(securityTestComputeUnitLimit).
		WithLoadedAccountsDataSizeLimit(solsendtx.MaxLoadedAccountsDataSizeBytes)

	builder := solana.NewTransactionBuilder().
		SetRecentBlockHash(blockhash).
		SetFeePayer(wallet.PublicKey).
		WithOpt(solana.TransactionV1Config(v1Config))

	for _, ix := range instructions {
		builder = builder.AddInstruction(ix)
	}

	tx, err := builder.Build()
	if err != nil {
		return solana.Signature{}, fmt.Errorf("build transaction: %w", err)
	}

	if version := tx.Message.GetVersion(); version != solana.MessageVersionV1 {
		return solana.Signature{}, fmt.Errorf("transaction is not v1 (message version enum %d)", version)
	}

	if _, err := tx.Sign(func(key solana.PublicKey) *solana.PrivateKey {
		if key.Equals(wallet.PublicKey) {
			return &wallet.PrivateKey
		}

		return nil
	}); err != nil {
		return solana.Signature{}, fmt.Errorf("sign transaction: %w", err)
	}

	sig, err := rpc.New(sc.jsonRPCAddr).SendTransactionWithOpts(ctx, tx, rpc.TransactionOpts{
		SkipPreflight: skipPreflight,
	})
	if err != nil {
		return solana.Signature{}, fmt.Errorf("send transaction: %w", err)
	}

	return sig, nil
}

// TransactionFailedError is returned for a transaction that landed on chain and failed.
type TransactionFailedError struct {
	Signature solana.Signature
	Err       any
	Logs      []string
}

func (e *TransactionFailedError) Error() string {
	return fmt.Sprintf("transaction %s failed: %v, logs: %v", e.Signature, e.Err, e.Logs)
}

// HasLog reports whether any log line of the failed transaction contains substr.
func (e *TransactionFailedError) HasLog(substr string) bool {
	for _, line := range e.Logs {
		if strings.Contains(line, substr) {
			return true
		}
	}

	return false
}

// WaitForFinalized waits until the transaction is finalized. It returns nil if the transaction succeeded
// and a *TransactionFailedError if it landed on chain and failed.
func (sc *TestSolanaChain) WaitForFinalized(ctx context.Context, sig solana.Signature) error {
	rpcClient := rpc.New(sc.jsonRPCAddr)
	timeout := time.After(MaxConfirmationWaitTime)

	for {
		txResult, err := rpcClient.GetTransaction(ctx, sig, &rpc.GetTransactionOpts{
			Commitment:                     rpc.CommitmentFinalized,
			MaxSupportedTransactionVersion: solcommon.MaxSupportedTransactionVersion(),
		})
		if err == nil && txResult != nil && txResult.Meta != nil {
			if txResult.Meta.Err != nil {
				return &TransactionFailedError{Signature: sig, Err: txResult.Meta.Err, Logs: txResult.Meta.LogMessages}
			}

			return nil
		} else if err != nil && !errors.Is(err, rpc.ErrNotFound) {
			return fmt.Errorf("get transaction %s: %w", sig, err)
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timeout:
			return fmt.Errorf("timeout while waiting for transaction %s", sig)
		case <-time.After(time.Second):
		}
	}
}

// resolveInstructions turns a transaction's compiled instructions back into instructions with account metas.
func resolveInstructions(tx *solana.Transaction) ([]solana.Instruction, error) {
	instructions := make([]solana.Instruction, 0, len(tx.Message.Instructions))

	for _, compiled := range tx.Message.Instructions {
		programID, err := tx.Message.Program(compiled.ProgramIDIndex)
		if err != nil {
			return nil, fmt.Errorf("resolve program id: %w", err)
		}

		accounts, err := compiled.ResolveInstructionAccounts(&tx.Message)
		if err != nil {
			return nil, fmt.Errorf("resolve instruction accounts: %w", err)
		}

		instructions = append(instructions, solana.NewInstruction(programID, accounts, compiled.Data))
	}

	return instructions, nil
}

func findInstruction(instructions []solana.Instruction, programID solana.PublicKey) (solana.Instruction, error) {
	for _, ix := range instructions {
		if ix.ProgramID().Equals(programID) {
			return ix, nil
		}
	}

	return nil, fmt.Errorf("no instruction of program %s", programID)
}

// SkylineMultipleProgramInstructionsError is the skyline program error raised when a transaction has more
// than one top-level skyline instruction. Only one skyline event may share a transaction signature.
const SkylineMultipleProgramInstructionsError = "MultipleProgramInstructions"

// SkylineInvalidBatchIDError is the skyline program error raised when a batch id is not above the last
// executed one.
const SkylineInvalidBatchIDError = "InvalidBatchId"

// SendTopLevelInstructions sends the instructions as one v1 transaction signed and paid by the wallet, with
// preflight skipped so a failing transaction still lands on chain. A zero blockhash means the latest one.
// It returns the signature and the result of WaitForFinalized: nil if the transaction succeeded, a
// *TransactionFailedError if it failed on chain.
func (sc *TestSolanaChain) SendTopLevelInstructions(
	ctx context.Context, privKey string, blockhash solana.Hash, instructions ...solana.Instruction,
) (solana.Signature, error) {
	wallet, err := solanawallet.NewWalletFromPrivateKey(privKey)
	if err != nil {
		return solana.Signature{}, err
	}

	if blockhash.IsZero() {
		txProvider, err := sc.GetTxProvider()
		if err != nil {
			return solana.Signature{}, err
		}

		if blockhash, err = txProvider.GetLatestBlockhash(ctx); err != nil {
			return solana.Signature{}, fmt.Errorf("get latest blockhash: %w", err)
		}
	}

	sig, err := sc.sendV1Transaction(ctx, wallet, blockhash, true, instructions...)
	if err != nil {
		return solana.Signature{}, err
	}

	return sig, sc.WaitForFinalized(ctx, sig)
}

// IsBlockhashValid reports whether a transaction with the given blockhash can still land on chain.
func (sc *TestSolanaChain) IsBlockhashValid(ctx context.Context, blockhash solana.Hash) (bool, error) {
	result, err := rpc.New(sc.jsonRPCAddr).IsBlockhashValid(ctx, blockhash, rpc.CommitmentProcessed)
	if err != nil {
		return false, fmt.Errorf("is blockhash %s valid: %w", blockhash, err)
	}

	return result.Value, nil
}

// WaitForExecutableBatch waits for a confirmed Solana batch after afterID that pays the receiver and whose
// blockhash is still valid, so it can still be executed. A batch whose blockhash has already expired (in
// e2e the oracle's Solana indexer can lag far behind the chain, so the batcher picks a stale blockhash) is
// skipped: the oracle reports it as failed and the bridge re-batches its transfers, up to the bridge's
// retry limit.
func (a *ApexSystem) WaitForExecutableBatch(
	ctx context.Context, sc *TestSolanaChain, afterID uint64, receiver solana.PublicKey, timeout time.Duration,
) (*ConfirmedBatch, *solsendtx.SolanaPayload, error) {
	deadline := time.Now().UTC().Add(timeout)

	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return nil, nil, fmt.Errorf("no executable batch after %d paying %s", afterID, receiver)
		}

		batch, payload, err := a.WaitForConfirmedBatch(ctx, ChainIDSolana, afterID, receiver, remaining)
		if err != nil {
			return nil, nil, err
		}

		valid, err := sc.IsBlockhashValid(ctx, solana.HashFromBytes(payload.Blockhash[:]))
		if err != nil {
			return nil, nil, err
		}

		if valid {
			return batch, payload, nil
		}

		fmt.Printf("signed batch %d has an expired blockhash, waiting for the re-batch\n", batch.ID)

		afterID = batch.ID
	}
}

// RejectedByInvalidBatchID reports whether err is a transaction that failed on chain with the skyline
// InvalidBatchId error.
func RejectedByInvalidBatchID(err error) bool {
	var failed *TransactionFailedError

	return errors.As(err, &failed) && failed.HasLog(SkylineInvalidBatchIDError)
}

// RejectedByMultipleProgramInstructions reports whether err is a transaction that failed on chain with the
// skyline MultipleProgramInstructions error.
func RejectedByMultipleProgramInstructions(err error) bool {
	var failed *TransactionFailedError

	return errors.As(err, &failed) && failed.HasLog(SkylineMultipleProgramInstructionsError)
}
