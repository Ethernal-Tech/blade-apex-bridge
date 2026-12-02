package e2e

import (
	"context"
	"fmt"
	"math/big"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/0xPolygon/polygon-edge/crypto"
	"github.com/0xPolygon/polygon-edge/e2e-polybft/cardanofw"
	"github.com/0xPolygon/polygon-edge/e2e-polybft/e2ehelper"
	"github.com/0xPolygon/polygon-edge/helper/hex"
	"github.com/0xPolygon/polygon-edge/jsonrpc"
	"github.com/0xPolygon/polygon-edge/txrelayer"
	"github.com/0xPolygon/polygon-edge/types"
	"github.com/Ethernal-Tech/ethgo"
	"github.com/Ethernal-Tech/ethgo/abi"
	"github.com/stretchr/testify/require"
)

// ABI fragments of the apex-evm-gateway contracts used by the replay test.
var (
	replayGatewayDepositMethod     = abi.MustNewMethod("function deposit(bytes _signature, uint256 _bitmap, bytes _data)")
	replayGatewayVersionMethod     = abi.MustNewMethod("function version() view returns (string v)")
	replayGatewayPredicateMethod   = abi.MustNewMethod("function nativeTokenPredicate() view returns (address addr)")
	replayPredicateLastBatchMethod = abi.MustNewMethod("function lastBatchId() view returns (uint64 id)")
	replayPredicateWalletMethod    = abi.MustNewMethod("function nativeTokenWallet() view returns (address addr)")

	replayDepositEvent = abi.MustNewEvent("event Deposit(bytes data)")

	replayWrongDestinationSelector     = crypto.Keccak256([]byte("WrongDestination()"))[:4]
	replayBatchAlreadyExecutedSelector = crypto.Keccak256([]byte("BatchAlreadyExecuted()"))[:4]

	// _data passed to Gateway.deposit is abi.encode(Deposits), a single dynamic tuple
	replayEVMBatchType = abi.MustNewType("tuple(tuple(uint64 batchId, uint64 ttlExpired, uint256 feeAmount, " +
		"tuple(address receiver, uint256 amount)[] receivers, uint256 chainId, address gateway) deposits)")
)

// replayExpectedGatewayVersion is the version of the Gateway with the destination check.
const replayExpectedGatewayVersion = "1.1.1"

type replayBatchReceiver struct {
	Receiver ethgo.Address `abi:"receiver"`
	Amount   *big.Int      `abi:"amount"`
}

type replayBatch struct {
	BatchID    uint64                `abi:"batchId"`
	TTLExpired uint64                `abi:"ttlExpired"`
	FeeAmount  *big.Int              `abi:"feeAmount"`
	Receivers  []replayBatchReceiver `abi:"receivers"`
	ChainID    *big.Int              `abi:"chainId"`
	Gateway    ethgo.Address         `abi:"gateway"`
}

// replaySignedBatch is one Gateway.deposit call as the relayer sent it.
type replaySignedBatch struct {
	txHash    types.Hash
	signature []byte
	bitmap    *big.Int
	data      []byte
	batch     replayBatch
}

// TestE2E_ApexBridge_EVMBatchCrossChainReplay checks that a signed EVM batch is bound to the Gateway it
// was signed for. Reactor runs a single EVM chain (Nexus), so the "other destination" is a second,
// independent set of gateway contracts deployed on Nexus with the same validator set as the bridge.
// The BLS signature of a real batch is therefore valid there, and only the destination check
// (chainId, gateway) in NativeTokenPredicate stops the replay.
//
// The test bridges Vector -> Nexus, takes the (signature, bitmap, data) of the relayer's Gateway.deposit
// tx on Nexus and:
//
//	A) submits the same calldata to the second Gateway from an unrelated account; it must revert with
//	   WrongDestination and move no funds and no lastBatchId;
//	B) submits it again to the bridge Gateway; it must revert with BatchAlreadyExecuted.
//
// Environment:
//
//	APEX_BRIDGE_BINARY               apex-bridge binary built with the destination fields
//	SKIP_GATEWAY_VERSION_CHECK=true  skip the Gateway version() precondition
//
// cd e2e-polybft/e2e
// go test -v -timeout 0 -run ^TestE2E_ApexBridge_EVMBatchCrossChainReplay$ github.com/0xPolygon/polygon-edge/e2e-polybft/e2e
func TestE2E_ApexBridge_EVMBatchCrossChainReplay(t *testing.T) {
	if cardanofw.ShouldSkipE2RRedundantTests() {
		t.Skip()
	}

	ctx, cncl := context.WithCancel(context.Background())
	defer cncl()

	apex := cardanofw.SetupAndRunApexBridge(
		t, ctx,
		cardanofw.WithVectorEnabled(true),
		cardanofw.WithNexusEnabled(true),
		cardanofw.WithUserCnt(1),
	)

	defer require.True(t, apex.ApexBridgeProcessesRunning())

	user := apex.Users[0]
	nexusChain := apex.GetChainMust(t, cardanofw.ChainIDNexus).(*cardanofw.TestEVMChain)

	nexusRPC, err := nexusChain.JSONRPC()
	require.NoError(t, err)

	nexusRPCAddr := apex.NexusInfo.JSONRPCAddr
	bridgeGateway := apex.NexusInfo.GatewayAddress

	// the second Gateway holds funds, so a replay that passed the destination check would pay out
	otherGatewayFunds := ethgo.Ether(100)

	otherGateway, err := nexusChain.DeployGatewayContracts(apex.GetBridgeDefaultJSONRPCAddr(), otherGatewayFunds)
	require.NoError(t, err)
	require.NotEqual(t, bridgeGateway, otherGateway)

	t.Logf("Nexus gateways: bridge=%s other=%s", bridgeGateway, otherGateway)

	// the contracts under test must be the fixed ones
	if os.Getenv("SKIP_GATEWAY_VERSION_CHECK") != "true" {
		for name, gateway := range map[string]types.Address{"bridge": bridgeGateway, "other": otherGateway} {
			version := replayCallString(t, nexusRPC, gateway, replayGatewayVersionMethod)
			require.Equal(t, replayExpectedGatewayVersion, version,
				"%s Gateway version is %q: the e2e must deploy the fixed apex-evm-gateway "+
					"(cardanofw.GatewayBranch) or set SKIP_GATEWAY_VERSION_CHECK=true", name, version)
		}
	}

	nexusChainID, err := nexusRPC.ChainID()
	require.NoError(t, err)

	// 1. Produce a legitimate EVM batch on Nexus.
	nexusFromBlock, err := nexusRPC.BlockNumber()
	require.NoError(t, err)

	// ExecuteSingleBridging waits for and checks the receiver balance on Nexus
	e2ehelper.ExecuteSingleBridging(
		t, ctx, apex, user, user, cardanofw.ChainIDVector, cardanofw.ChainIDNexus,
		cardanofw.WeiToDfm(ethgo.Ether(1)))

	// 2. Read the relayer's Gateway.deposit call from Nexus.
	receiverOnNexus := types.StringToAddress(user.GetAddress(cardanofw.ChainIDNexus))
	signed := findReplaySignedBatch(t, nexusRPC, bridgeGateway, nexusFromBlock, receiverOnNexus)

	t.Logf("Nexus batch: tx=%s id=%d ttl=%d fee=%s bitmap=%s receivers=%+v chainId=%s gateway=%s",
		signed.txHash, signed.batch.BatchID, signed.batch.TTLExpired, signed.batch.FeeAmount,
		signed.bitmap, signed.batch.Receivers, signed.batch.ChainID, signed.batch.Gateway)

	require.Equal(t, bridgeGateway, types.Address(signed.batch.Gateway),
		"signed batch must carry the bridge Gateway address")
	require.Equal(t, 0, nexusChainID.Cmp(signed.batch.ChainID),
		"signed batch must carry the Nexus eth_chainId %s, got %s", nexusChainID, signed.batch.ChainID)

	t.Run("A. Replaying the batch on another Gateway reverts with WrongDestination", func(t *testing.T) {
		otherPredicate := replayCallAddress(t, nexusRPC, otherGateway, replayGatewayPredicateMethod)
		otherWallet := replayCallAddress(t, nexusRPC, otherPredicate, replayPredicateWalletMethod)

		// precondition: without the destination check the replay would be executed and paid out
		lastBatchBefore := replayCallUint64(t, nexusRPC, otherPredicate, replayPredicateLastBatchMethod)
		require.Less(t, lastBatchBefore, signed.batch.BatchID,
			"precondition: the other Gateway lastBatchId must be lower than the batch id")

		walletBefore, err := nexusRPC.GetBalance(otherWallet, jsonrpc.LatestBlockNumberOrHash)
		require.NoError(t, err)
		require.Positive(t, walletBefore.Sign(), "precondition: the other Gateway must hold funds")

		attacker := newFundedReplayAttacker(t, nexusChain, nexusRPC, nexusRPCAddr)
		balancesBefore := replayReceiverBalances(t, nexusRPC, signed.batch)

		// the revert reason is checked exactly: InvalidSignature here would mean the second Gateway
		// does not share the validator set and the destination check was never reached
		requireReplayCallRevertsWith(t, nexusRPC, attacker.Address(), otherGateway, signed,
			replayWrongDestinationSelector, "WrongDestination")

		receipt, sendErr := trySendReplayDeposit(nexusRPCAddr, attacker, otherGateway, signed)
		requireReplayReverted(t, receipt, sendErr, replayWrongDestinationSelector, "WrongDestination")

		balancesAfter := replayReceiverBalances(t, nexusRPC, signed.batch)

		for _, r := range signed.batch.Receivers {
			addr := types.Address(r.Receiver)
			require.Equal(t, 0, balancesAfter[addr].Cmp(balancesBefore[addr]),
				"receiver %s balance changed: %s -> %s", addr, balancesBefore[addr], balancesAfter[addr])
		}

		walletAfter, err := nexusRPC.GetBalance(otherWallet, jsonrpc.LatestBlockNumberOrHash)
		require.NoError(t, err)
		require.Equal(t, 0, walletAfter.Cmp(walletBefore),
			"other Gateway wallet balance changed: %s -> %s", walletBefore, walletAfter)

		require.Equal(t, lastBatchBefore,
			replayCallUint64(t, nexusRPC, otherPredicate, replayPredicateLastBatchMethod),
			"other Gateway lastBatchId must not move")
	})

	t.Run("B. Second submission on the bridge Gateway reverts with BatchAlreadyExecuted", func(t *testing.T) {
		attacker := newFundedReplayAttacker(t, nexusChain, nexusRPC, nexusRPCAddr)

		bridgePredicate := replayCallAddress(t, nexusRPC, bridgeGateway, replayGatewayPredicateMethod)
		lastBatchBefore := replayCallUint64(t, nexusRPC, bridgePredicate, replayPredicateLastBatchMethod)

		requireReplayCallRevertsWith(t, nexusRPC, attacker.Address(), bridgeGateway, signed,
			replayBatchAlreadyExecutedSelector, "BatchAlreadyExecuted")

		receipt, sendErr := trySendReplayDeposit(nexusRPCAddr, attacker, bridgeGateway, signed)
		requireReplayReverted(t, receipt, sendErr, replayBatchAlreadyExecutedSelector, "BatchAlreadyExecuted")

		require.Equal(t, lastBatchBefore,
			replayCallUint64(t, nexusRPC, bridgePredicate, replayPredicateLastBatchMethod),
			"bridge Gateway lastBatchId must not move")
	})

	// the bridge keeps working after the replay attempts
	e2ehelper.ExecuteSingleBridging(
		t, ctx, apex, user, user, cardanofw.ChainIDVector, cardanofw.ChainIDNexus,
		cardanofw.WeiToDfm(ethgo.Ether(1)))
}

// requireReplayReverted accepts either a failed send/estimate or a receipt with a failed status;
// a successful receipt fails the test.
func requireReplayReverted(
	t *testing.T, receipt *ethgo.Receipt, sendErr error, selector []byte, name string,
) {
	t.Helper()

	if sendErr != nil {
		msg := strings.ToLower(sendErr.Error())
		t.Logf("%s: send failed: %v", name, sendErr)

		// the error is only informative: some nodes do not return revert data
		if !strings.Contains(msg, strings.ToLower(name)) && !strings.Contains(msg, hex.EncodeToString(selector)) {
			t.Logf("%s: error does not name the custom error; relying on unchanged state", name)
		}

		return
	}

	require.NotNil(t, receipt)
	require.NotEqual(t, uint64(types.ReceiptSuccess), receipt.Status,
		"%s expected, but the tx succeeded (tx %s)", name, receipt.TransactionHash)
	t.Logf("%s: tx %s failed with status %d", name, receipt.TransactionHash, receipt.Status)
}

// requireReplayCallRevertsWith simulates the replay with eth_call from the attacker and requires the
// revert data to carry the given custom error selector. Blade returns the revert data in the JSON-RPC
// error (error.data), which the client includes in the error text, so the reason is checked exactly
// and a revert for any other reason (InvalidSignature, out of gas, ...) fails the test.
func requireReplayCallRevertsWith(
	t *testing.T, rpc *jsonrpc.EthClient, from, gateway types.Address, signed *replaySignedBatch,
	selector []byte, name string,
) {
	t.Helper()

	input, err := replayGatewayDepositMethod.Encode([]interface{}{signed.signature, signed.bitmap, signed.data})
	require.NoError(t, err)

	_, callErr := rpc.Call(&jsonrpc.CallMsg{From: from, To: &gateway, Data: input}, jsonrpc.LatestBlockNumber, nil)
	require.Error(t, callErr, "eth_call of the replay must revert with %s", name)

	selectorHex := strings.TrimPrefix(hex.EncodeToHex(selector), "0x")
	require.Contains(t, strings.ToLower(callErr.Error()), selectorHex,
		"eth_call of the replay must revert with %s (selector 0x%s), got: %v", name, selectorHex, callErr)
	t.Logf("%s: eth_call reverted with selector 0x%s", name, selectorHex)
}

// findReplaySignedBatch returns the latest Gateway.deposit call since fromBlock that pays the receiver.
func findReplaySignedBatch(
	t *testing.T, rpc *jsonrpc.EthClient, gateway types.Address, fromBlock uint64, receiver types.Address,
) *replaySignedBatch {
	t.Helper()

	from := ethgo.BlockNumber(fromBlock)
	to := ethgo.Latest
	depositTopic := replayDepositEvent.ID()

	logs, err := rpc.GetLogs(&ethgo.LogFilter{
		Address: []ethgo.Address{ethgo.Address(gateway)},
		Topics:  [][]*ethgo.Hash{{&depositTopic}},
		From:    &from,
		To:      &to,
	})
	require.NoError(t, err)

	for i := len(logs) - 1; i >= 0; i-- {
		tx, err := rpc.GetTransactionByHash(types.Hash(logs[i].TransactionHash))
		require.NoError(t, err)
		require.NotNil(t, tx)

		signed, err := decodeReplayDepositCall(tx.Input())
		if err != nil {
			t.Logf("skipping Deposit log in tx %s: %v", logs[i].TransactionHash, err)

			continue
		}

		signed.txHash = tx.Hash()

		for _, r := range signed.batch.Receivers {
			if types.Address(r.Receiver) == receiver {
				return signed
			}
		}
	}

	require.FailNow(t, fmt.Sprintf("no Gateway.deposit on Nexus since block %d pays %s", fromBlock, receiver))

	return nil
}

func decodeReplayDepositCall(input []byte) (*replaySignedBatch, error) {
	methodID := replayGatewayDepositMethod.ID()
	if len(input) < len(methodID) || !strings.EqualFold(hex.EncodeToHex(input[:4]), hex.EncodeToHex(methodID)) {
		return nil, fmt.Errorf("tx input is not a Gateway.deposit call")
	}

	args, err := replayGatewayDepositMethod.Inputs.Decode(input[4:])
	if err != nil {
		return nil, fmt.Errorf("decode deposit args: %w", err)
	}

	argsMap, ok := args.(map[string]interface{})
	if !ok {
		return nil, fmt.Errorf("unexpected deposit args type %T", args)
	}

	signature, _ := argsMap["_signature"].([]byte)
	bitmap, _ := argsMap["_bitmap"].(*big.Int)
	data, _ := argsMap["_data"].([]byte)

	if signature == nil || bitmap == nil || data == nil {
		return nil, fmt.Errorf("missing deposit args: %+v", argsMap)
	}

	var wrapper struct {
		Deposits replayBatch `abi:"deposits"`
	}

	if err := replayEVMBatchType.DecodeStruct(data, &wrapper); err != nil {
		return nil, fmt.Errorf("decode batch data: %w", err)
	}

	return &replaySignedBatch{
		signature: signature,
		bitmap:    bitmap,
		data:      data,
		batch:     wrapper.Deposits,
	}, nil
}

func replayCall(
	t *testing.T, rpc *jsonrpc.EthClient, to types.Address, method *abi.Method, args ...interface{},
) map[string]interface{} {
	t.Helper()

	if args == nil {
		args = []interface{}{}
	}

	input, err := method.Encode(args)
	require.NoError(t, err)

	outHex, err := rpc.Call(&jsonrpc.CallMsg{To: &to, Data: input}, jsonrpc.LatestBlockNumber, nil)
	require.NoError(t, err, "call %s on %s", method.Name, to)

	out, err := hex.DecodeHex(outHex)
	require.NoError(t, err)

	res, err := method.Decode(out)
	require.NoError(t, err, "decode %s output %s", method.Name, outHex)

	return res
}

func replayCallAddress(t *testing.T, rpc *jsonrpc.EthClient, to types.Address, method *abi.Method) types.Address {
	t.Helper()

	addr, ok := replayCall(t, rpc, to, method)["addr"].(ethgo.Address)
	require.True(t, ok)

	return types.Address(addr)
}

func replayCallUint64(t *testing.T, rpc *jsonrpc.EthClient, to types.Address, method *abi.Method) uint64 {
	t.Helper()

	val, ok := replayCall(t, rpc, to, method)["id"].(uint64)
	require.True(t, ok)

	return val
}

func replayCallString(t *testing.T, rpc *jsonrpc.EthClient, to types.Address, method *abi.Method) string {
	t.Helper()

	val, ok := replayCall(t, rpc, to, method)["v"].(string)
	require.True(t, ok)

	return val
}

// replayReceiverBalances returns the native balance of every receiver of the batch.
func replayReceiverBalances(t *testing.T, rpc *jsonrpc.EthClient, batch replayBatch) map[types.Address]*big.Int {
	t.Helper()

	res := make(map[types.Address]*big.Int, len(batch.Receivers))

	for _, r := range batch.Receivers {
		receiver := types.Address(r.Receiver)

		balance, err := rpc.GetBalance(receiver, jsonrpc.LatestBlockNumberOrHash)
		require.NoError(t, err)

		res[receiver] = balance
	}

	return res
}

// newFundedReplayAttacker creates a fresh account, unrelated to the bridge, with gas money on the chain.
func newFundedReplayAttacker(
	t *testing.T, chain *cardanofw.TestEVMChain, rpc *jsonrpc.EthClient, rpcAddr string,
) *crypto.ECDSAKey {
	t.Helper()

	attacker, err := crypto.GenerateECDSAKey()
	require.NoError(t, err)

	adminKeyHex, err := chain.GetAdminPrivateKey()
	require.NoError(t, err)

	adminECDSA, err := crypto.HexToECDSA(adminKeyHex)
	require.NoError(t, err)

	admin := crypto.NewECDSAKey(adminECDSA)
	attackerAddr := attacker.Address()

	relayer, err := newReplayTxRelayer(rpcAddr)
	require.NoError(t, err)

	receipt, err := relayer.SendTransaction(types.NewTx(types.NewLegacyTx(
		types.WithFrom(admin.Address()),
		types.WithTo(&attackerAddr),
		types.WithValue(ethgo.Ether(10)),
	)), admin)
	require.NoError(t, err)
	require.Equal(t, uint64(types.ReceiptSuccess), receipt.Status)

	balance, err := rpc.GetBalance(attackerAddr, jsonrpc.LatestBlockNumberOrHash)
	require.NoError(t, err)
	require.Positive(t, balance.Sign())

	return attacker
}

func newReplayTxRelayer(rpcAddr string) (txrelayer.TxRelayer, error) {
	return txrelayer.NewTxRelayer(
		txrelayer.WithIPAddress(rpcAddr),
		txrelayer.WithReceiptsTimeout(time.Minute),
		txrelayer.WithEstimateGasFallback(),
	)
}

func trySendReplayDeposit(
	rpcAddr string, attacker *crypto.ECDSAKey, gateway types.Address, signed *replaySignedBatch,
) (*ethgo.Receipt, error) {
	input, err := replayGatewayDepositMethod.Encode([]interface{}{signed.signature, signed.bitmap, signed.data})
	if err != nil {
		return nil, err
	}

	relayer, err := newReplayTxRelayer(rpcAddr)
	if err != nil {
		return nil, err
	}

	return relayer.SendTransaction(types.NewTx(types.NewLegacyTx(
		types.WithFrom(attacker.Address()),
		types.WithTo(&gateway),
		types.WithInput(input),
	)), attacker)
}
