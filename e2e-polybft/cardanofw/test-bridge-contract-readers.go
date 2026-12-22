package cardanofw

import (
	"errors"
	"fmt"
	"math/big"

	"github.com/0xPolygon/polygon-edge/consensus/polybft/contractsapi"
	"github.com/0xPolygon/polygon-edge/contracts"
	"github.com/0xPolygon/polygon-edge/helper/common"
	"github.com/0xPolygon/polygon-edge/txrelayer"
	"github.com/0xPolygon/polygon-edge/types"
	"github.com/Ethernal-Tech/ethgo/abi"
)

var chainTokenQuantityMethod = abi.MustNewMethod(
	"function chainTokenQuantity(uint8 chainId) view returns (uint256 quantity)")

var lastConfirmedTxNonceMethod = abi.MustNewMethod(
	"function lastConfirmedTxNonce(uint8 chainId) view returns (uint64 nonce)")

// GetChainTokenQuantity returns the currency the bridge contract holds for the chain
// (ChainTokens.chainTokenQuantity), in the chain's own units on Blade (wei for Bitcoin).
func (a *ApexSystem) GetChainTokenQuantity(chainID ChainID) (*big.Int, error) {
	if a.ChainTokensAddr == "" {
		return nil, errors.New("the ChainTokens contract is not deployed yet")
	}

	input, err := chainTokenQuantityMethod.Encode([]any{ChainIDToInt(chainID)})
	if err != nil {
		return nil, err
	}

	response, err := a.callBridgeContract(types.StringToAddress(a.ChainTokensAddr), input)
	if err != nil {
		return nil, fmt.Errorf("chainTokenQuantity(%s): %w", chainID, err)
	}

	quantity, ok := new(big.Int).SetString(trim0x(response), 16)
	if !ok {
		return nil, fmt.Errorf("chainTokenQuantity(%s): unexpected response %q", chainID, response)
	}

	return quantity, nil
}

// GetLastConfirmedBatchID returns the id of the last batch the validators confirmed on Blade for
// the destination chain (SignedBatches.getConfirmedBatchId); 0 before the first batch.
func (a *ApexSystem) GetLastConfirmedBatchID(chainID ChainID) (uint64, error) {
	input, err := contractsapi.ApexBridgeContracts.SignedBatches.Abi.GetMethod("getConfirmedBatchId").
		Encode([]any{ChainIDToInt(chainID)})
	if err != nil {
		return 0, err
	}

	response, err := a.callBridgeContract(contracts.SignedBatches, input)
	if err != nil {
		return 0, fmt.Errorf("getConfirmedBatchId(%s): %w", chainID, err)
	}

	return common.ParseUint64orHex(&response)
}

// GetLastConfirmedTxNonce returns how many bridging requests to the destination chain the
// validators have confirmed on Blade since the start, batched or not (Claims.lastConfirmedTxNonce).
func (a *ApexSystem) GetLastConfirmedTxNonce(chainID ChainID) (uint64, error) {
	input, err := lastConfirmedTxNonceMethod.Encode([]any{ChainIDToInt(chainID)})
	if err != nil {
		return 0, err
	}

	response, err := a.callBridgeContract(contracts.Claims, input)
	if err != nil {
		return 0, fmt.Errorf("lastConfirmedTxNonce(%s): %w", chainID, err)
	}

	return common.ParseUint64orHex(&response)
}

func (a *ApexSystem) callBridgeContract(to types.Address, input []byte) (string, error) {
	txRelayer, err := txrelayer.NewTxRelayer(txrelayer.WithIPAddress(a.GetBridgeDefaultJSONRPCAddr()))
	if err != nil {
		return "", err
	}

	return txRelayer.Call(types.ZeroAddress, to, input)
}
