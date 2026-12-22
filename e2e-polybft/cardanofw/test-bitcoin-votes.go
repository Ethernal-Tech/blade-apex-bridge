package cardanofw

import (
	"bytes"
	"errors"
	"fmt"
	"math/big"

	validatorHelper "github.com/0xPolygon/polygon-edge/command/validator/helper"
	"github.com/0xPolygon/polygon-edge/consensus/polybft/contractsapi"
	"github.com/0xPolygon/polygon-edge/contracts"
	"github.com/0xPolygon/polygon-edge/e2e-polybft/btcfw"
	"github.com/0xPolygon/polygon-edge/jsonrpc"
	"github.com/0xPolygon/polygon-edge/txrelayer"
	"github.com/0xPolygon/polygon-edge/types"
	"github.com/Ethernal-Tech/ethgo"
)

const (
	bitcoinVoteMethod = "submitSignedBatchBitcoin"
	bitcoinVoteGas    = 10_000_000
	// a witness is the x-only key (32 bytes), the number of signatures (1 byte) and for each the input
	// index (2 bytes) and the signature (64 bytes)
	witnessKeySize    = 32
	witnessHeaderSize = 33
	witnessEntrySize  = 66
	witnessIndexSize  = 2
)

// BitcoinBatchVote is a signed Bitcoin batch a validator has sent to Blade.
type BitcoinBatchVote struct {
	From  types.Address
	batch map[string]any
}

// WithSignatures returns a copy of the vote with other signatures.
func (v BitcoinBatchVote) WithSignatures(payment, fee []byte) BitcoinBatchVote {
	batch := make(map[string]any, len(v.batch))
	for key, value := range v.batch {
		batch[key] = value
	}

	batch["signature"], batch["feeSignature"] = payment, fee

	return BitcoinBatchVote{From: v.From, batch: batch}
}

// Garbage returns the vote with well formed witnesses of the keys whose signatures are all wrong.
func (v BitcoinBatchVote) Garbage(keys btcfw.ValidatorKeys) (BitcoinBatchVote, error) {
	payment, ok1 := v.batch["signature"].([]byte)
	fee, ok2 := v.batch["feeSignature"].([]byte)

	if !ok1 || !ok2 || len(payment) <= witnessHeaderSize || len(fee) <= witnessHeaderSize {
		return BitcoinBatchVote{}, errors.New("the vote has no signatures")
	}

	return v.WithSignatures(garbageWitness(payment, keys.Payment[:]), garbageWitness(fee, keys.Fee[:])), nil
}

func garbageWitness(witness, key []byte) []byte {
	garbage := bytes.Clone(witness)
	copy(garbage[:witnessKeySize], key)

	for entry := witnessHeaderSize; entry+witnessEntrySize <= len(garbage); entry += witnessEntrySize {
		for i := entry + witnessIndexSize; i < entry+witnessEntrySize; i++ {
			garbage[i] ^= 0xff
		}
	}

	return garbage
}

func (v BitcoinBatchVote) encode() ([]byte, error) {
	return contractsapi.ApexBridgeContracts.Bridge.Abi.GetMethod(bitcoinVoteMethod).Encode([]any{v.batch})
}

// GetBitcoinBatchVotes returns the Bitcoin batch votes in the blocks of Blade from the given one on.
func (a *ApexSystem) GetBitcoinBatchVotes(fromBlock uint64) ([]BitcoinBatchVote, error) {
	client, err := jsonrpc.NewEthClient(a.GetBridgeDefaultJSONRPCAddr())
	if err != nil {
		return nil, err
	}

	tip, err := client.BlockNumber()
	if err != nil {
		return nil, err
	}

	var (
		votes  []BitcoinBatchVote
		method = contractsapi.ApexBridgeContracts.Bridge.Abi.GetMethod(bitcoinVoteMethod)
	)

	for number := fromBlock; number <= tip; number++ {
		block, err := client.GetBlockByNumber(jsonrpc.BlockNumber(number), true)
		if err != nil {
			return nil, fmt.Errorf("block %d: %w", number, err)
		}

		for _, tx := range block.Transactions {
			if tx.To() == nil || *tx.To() != contracts.Bridge || !bytes.HasPrefix(tx.Input(), method.ID()) {
				continue
			}

			decoded, err := method.Inputs.Decode(tx.Input()[len(method.ID()):])
			if err != nil {
				return nil, fmt.Errorf("vote %s: %w", tx.Hash(), err)
			}

			args, ok := decoded.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("vote %s: unexpected arguments %T", tx.Hash(), decoded)
			}

			batch, ok := args["_signedBatch"].(map[string]any)
			if !ok {
				return nil, fmt.Errorf("vote %s has no batch", tx.Hash())
			}

			votes = append(votes, BitcoinBatchVote{From: tx.From(), batch: batch})
		}
	}

	return votes, nil
}

// CheckBitcoinBatchVote runs the vote as a call from the address: the error tells why Blade refuses it.
func (a *ApexSystem) CheckBitcoinBatchVote(from types.Address, vote BitcoinBatchVote) error {
	input, err := vote.encode()
	if err != nil {
		return err
	}

	txRelayer, err := txrelayer.NewTxRelayer(txrelayer.WithIPAddress(a.GetBridgeDefaultJSONRPCAddr()))
	if err != nil {
		return err
	}

	_, err = txRelayer.Call(from, contracts.Bridge, input)

	return err
}

// SendBitcoinBatchVote sends the vote to Blade from the account of the validator and returns the
// receipt. The components of the validator use the same account, so they must not run.
func (a *ApexSystem) SendBitcoinBatchVote(
	validator *TestApexValidator, vote BitcoinBatchVote,
) (*ethgo.Receipt, error) {
	input, err := vote.encode()
	if err != nil {
		return nil, err
	}

	account, err := validatorHelper.GetAccountFromDir(validator.server.DataDir())
	if err != nil {
		return nil, err
	}

	txRelayer, err := txrelayer.NewTxRelayer(txrelayer.WithIPAddress(a.GetBridgeDefaultJSONRPCAddr()))
	if err != nil {
		return nil, err
	}

	return txRelayer.SendTransaction(types.NewTx(types.NewLegacyTx(
		types.WithTo(&contracts.Bridge),
		types.WithInput(input),
		types.WithGas(bitcoinVoteGas),
		types.WithValue(big.NewInt(0)),
	)), account.Ecdsa)
}

// Address returns the account of the validator on Blade.
func (cv *TestApexValidator) Address() (types.Address, error) {
	account, err := validatorHelper.GetAccountFromDir(cv.server.DataDir())
	if err != nil {
		return types.Address{}, err
	}

	return account.Ecdsa.Address(), nil
}
