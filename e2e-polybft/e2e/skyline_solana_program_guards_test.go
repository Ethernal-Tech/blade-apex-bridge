package e2e

import (
	"context"
	"fmt"
	"math/big"
	"testing"
	"time"

	"github.com/0xPolygon/polygon-edge/e2e-polybft/cardanofw"
	"github.com/0xPolygon/polygon-edge/e2e-polybft/e2ehelper"
	solsendtx "github.com/Ethernal-Tech/solana-infrastructure/sendtx"
	"github.com/gagliardetto/solana-go"
	"github.com/stretchr/testify/require"
)

const (
	programGuardsAPIKey           = "test_api_key"
	programGuardsMaxWaitTimeSec   = 600
	programGuardsRetryIntervalSec = 10

	// how long a test watches that a rejected or dropped action has no effect on the bridge: several
	// oracle and claims-submission rounds
	programGuardsObserveWindow = 60 * time.Second

	// wSOL moved by each hot_wallet_increment the tests send
	programGuardsHotWalletIncrementLamports = 1_000_000
)

// programGuardsEnv is a running skyline bridge with Solana and Nexus, where the attacker can fund Solana
// batches from Nexus.
type programGuardsEnv struct {
	ctx          context.Context
	apex         *cardanofw.ApexSystem
	solanaConfig *cardanofw.TestSolanaChainConfig
	solanaChain  *cardanofw.TestSolanaChain
	attacker     *cardanofw.TestApexUser
	victim       *cardanofw.TestApexUser
	batchTokens  *cardanofw.BridgingTokensInfo
	wsolTokens   *cardanofw.BridgingTokensInfo
}

func setupProgramGuardsEnv(t *testing.T, ctx context.Context) *programGuardsEnv {
	t.Helper()

	primeConfig, cardanoConfig := cardanofw.NewPrimeChainConfig(), cardanofw.NewCardanoChainConfig(true)
	vectorConfig := cardanofw.NewVectorChainConfig(map[uint16]string{
		cardanofw.ASOLTokenID: cardanofw.ASOLTokenName,
		cardanofw.USDTTokenID: cardanofw.USDTTokenName,
	})
	nexusConfig := cardanofw.NewNexusChainConfig(true)
	solanaConfig := cardanofw.NewSolanaChainConfig(true)

	apex := cardanofw.SetupAndRunSkylineBridge(
		t, ctx,
		cardanofw.WithAPIKey(programGuardsAPIKey),
		cardanofw.WithCardanoConfig(cardanoConfig),
		cardanofw.WithPrimeConfig(primeConfig),
		cardanofw.WithVectorConfig(vectorConfig),
		cardanofw.WithSolanaConfig(solanaConfig),
		cardanofw.WithNexusConfig(nexusConfig),
		cardanofw.WithUserCnt(2),
	)

	env := &programGuardsEnv{
		ctx:          ctx,
		apex:         apex,
		solanaConfig: solanaConfig,
		solanaChain:  apex.GetChainMust(t, cardanofw.ChainIDSolana).(*cardanofw.TestSolanaChain),
		attacker:     apex.Users[0],
		victim:       apex.Users[1],
	}

	// Solana batches are funded from Nexus, so a batch pays only the victim
	nexusChain := apex.GetChainMust(t, cardanofw.ChainIDNexus).(*cardanofw.TestEVMChain)

	err := nexusChain.FundUsersWithToken(env.attacker.GetAddress(cardanofw.ChainIDNexus),
		cardanofw.DfmToWei(big.NewInt(400_000_000)), cardanofw.NSTokenID)
	require.NoError(t, err)

	env.batchTokens, err = apex.GetBridgingTokensInfo(cardanofw.ChainIDNexus, cardanofw.ChainIDSolana, cardanofw.NSTokenID)
	require.NoError(t, err)

	env.wsolTokens, err = apex.GetBridgingTokensInfo(cardanofw.ChainIDSolana, cardanofw.ChainIDVector, cardanofw.WSOLTokenID)
	require.NoError(t, err)

	// Warm-up with the relayer running: the oracle's Solana indexer starts far behind the chain in e2e, and
	// until it catches up every Solana batch gets an already expired blockhash and is re-batched. A Solana
	// payment that goes through shows it has caught up.
	e2ehelper.ExecuteSingleBridging(
		t, ctx, apex, env.attacker, env.victim, cardanofw.ChainIDNexus, cardanofw.ChainIDSolana,
		cardanofw.ApexToWei(big.NewInt(1)), cardanofw.NSTokenID, true)

	return env
}

func (e *programGuardsEnv) balanceOf(
	t *testing.T, user *cardanofw.TestApexUser, chainID cardanofw.ChainID, token string,
) *big.Int {
	t.Helper()

	balance, err := e.apex.GetBalanceWithTokenName(e.ctx, user, chainID, token)
	require.NoError(t, err)

	return cardanofw.SetOrDefault(balance[token], big.NewInt(0))
}

func (e *programGuardsEnv) chainTokenQuantity(t *testing.T) *big.Int {
	t.Helper()

	quantity, err := e.apex.GetChainTokenQuantity(cardanofw.ChainIDSolana)
	require.NoError(t, err)

	return quantity
}

// wsolRequest is the attacker's Solana -> Vector wSOL bridging request of amountWei to themselves.
func (e *programGuardsEnv) wsolRequest(amountWei *big.Int) cardanofw.BridgingRequestParams {
	return cardanofw.BridgingRequestParams{
		Ctx:         e.ctx,
		DestChainID: cardanofw.ChainIDVector,
		PrivateKey:  e.attacker.SolanaWallet.PrivateKey.String(),
		Receivers: map[string]cardanofw.ReceiverAmount{
			e.attacker.GetAddress(cardanofw.ChainIDVector): {
				TokenID: cardanofw.WSOLTokenID,
				Amount:  amountWei,
			},
		},
		FeeAmount:    e.solanaConfig.MinBridgingFee,
		OperationFee: e.solanaConfig.MinOperationFee,
	}
}

// signedBatch is a validator-signed Solana batch that pays the victim, waiting to be executed.
type signedBatch struct {
	batch          *cardanofw.ConfirmedBatch
	payload        *solsendtx.SolanaPayload
	signaturePairs map[solana.PublicKey]solana.Signature
	amount         *big.Int
	victimPrev     *big.Int
}

// createSignedBatchWithRelayerStopped stops the relayer, so the attacker is the only one who can execute the
// next batch, bridges amount from Nexus to the victim and waits for the signed Solana batch. The returned
// restart function starts the relayer again if the test has not done so.
func (e *programGuardsEnv) createSignedBatchWithRelayerStopped(t *testing.T) (*signedBatch, func() error) {
	t.Helper()

	victimPrev := e.balanceOf(t, e.victim, cardanofw.ChainIDSolana, e.batchTokens.DstTokenName)

	lastBatch, err := e.apex.GetConfirmedBatch(cardanofw.ChainIDSolana)
	require.NoError(t, err)

	require.NoError(t, e.apex.StopRelayer())

	relayerStopped := true
	restart := func() error {
		if !relayerStopped {
			return nil
		}

		relayerStopped = false

		return e.apex.StartRelayer(e.ctx)
	}

	amount := cardanofw.ApexToWei(big.NewInt(1))

	txHash, err := e.apex.SubmitBridgingRequest(cardanofw.SubmitBridgingRequestData{
		Context:          e.ctx,
		SourceChain:      cardanofw.ChainIDNexus,
		DestinationChain: cardanofw.ChainIDSolana,
		Sender:           e.attacker,
		WeiAmount:        amount,
		SrcTokenID:       cardanofw.NSTokenID,
		Receivers:        []*cardanofw.TestApexUser{e.victim},
		TokensInfo:       e.batchTokens,
		// the relayer is stopped, so the payment on Solana only comes from the attacker
		SkipDestinationWait: true,
	})
	require.NoError(t, err)

	fmt.Printf("bridging to the victim submitted on nexus: %s\n", txHash)

	batch, payload, err := e.apex.WaitForExecutableBatch(e.ctx, e.solanaChain, lastBatch.ID,
		e.victim.SolanaWallet.PublicKey, programGuardsMaxWaitTimeSec*time.Second)
	require.NoError(t, err)

	fmt.Printf("signed batch %d for the victim found on the bridge\n", batch.ID)

	validatorKeys, err := e.apex.GetSolanaValidatorKeys(cardanofw.ChainIDSolana)
	require.NoError(t, err)

	signaturePairs := cardanofw.SolanaSignaturePairs(validatorKeys, batch.Signatures, batch.RawTransaction)
	require.NotEmpty(t, signaturePairs)

	return &signedBatch{
		batch:          batch,
		payload:        payload,
		signaturePairs: signaturePairs,
		amount:         amount,
		victimPrev:     victimPrev,
	}, restart
}

// Test_SkylineSolana_OneProgramInstructionPerTx checks that the skyline program rejects a transaction with
// more than one top-level skyline instruction (MultipleProgramInstructions),
// so two skyline events can no longer share a transaction signature through top-level instructions. Each
// rejected transaction lands on chain (preflight skipped) and must have no effect on the bridge.
func Test_SkylineSolana_OneProgramInstructionPerTx(t *testing.T) {
	if cardanofw.ShouldSkipE2RRedundantTests() {
		t.Skip()
	}

	ctx, cncl := context.WithCancel(context.Background())
	defer cncl()

	env := setupProgramGuardsEnv(t, ctx)
	defer require.True(t, env.apex.ApexBridgeProcessesRunning())

	attackerKey := env.attacker.SolanaWallet.PrivateKey.String()
	requestAmount := cardanofw.LamportToWei(env.solanaConfig.MinTokenBridgingAmount)

	// requireNoBridging checks that, over the observation window, the attacker's wSOL stays where it was on
	// Solana, nothing reaches the attacker on Vector and, unless quantityPrev is nil, the bridge's Solana
	// token quantity is unchanged.
	requireNoBridging := func(t *testing.T, wsolPrev, vectorPrev, quantityPrev *big.Int) {
		t.Helper()

		time.Sleep(programGuardsObserveWindow)

		require.Equal(t, wsolPrev, env.balanceOf(t, env.attacker, cardanofw.ChainIDSolana, env.wsolTokens.SrcTokenName))
		require.Equal(t, vectorPrev, env.balanceOf(t, env.attacker, cardanofw.ChainIDVector, env.wsolTokens.DstTokenName))

		if quantityPrev != nil {
			require.Equal(t, quantityPrev, env.chainTokenQuantity(t))
		}
	}

	t.Run("two bridge requests", func(t *testing.T) {
		wsolPrev := env.balanceOf(t, env.attacker, cardanofw.ChainIDSolana, env.wsolTokens.SrcTokenName)
		vectorPrev := env.balanceOf(t, env.attacker, cardanofw.ChainIDVector, env.wsolTokens.DstTokenName)
		quantityPrev := env.chainTokenQuantity(t)

		first, err := env.solanaChain.BridgeRequestInstruction(env.wsolRequest(requestAmount))
		require.NoError(t, err)

		second, err := env.solanaChain.BridgeRequestInstruction(
			env.wsolRequest(new(big.Int).Mul(requestAmount, big.NewInt(2))))
		require.NoError(t, err)

		sig, err := env.solanaChain.SendTopLevelInstructions(ctx, attackerKey, solana.Hash{}, first, second)
		require.True(t, cardanofw.RejectedByMultipleProgramInstructions(err), "tx %s: %v", sig, err)

		requireNoBridging(t, wsolPrev, vectorPrev, quantityPrev)
	})

	t.Run("bridge request and hot wallet increment", func(t *testing.T) {
		wsolPrev := env.balanceOf(t, env.attacker, cardanofw.ChainIDSolana, env.wsolTokens.SrcTokenName)
		vectorPrev := env.balanceOf(t, env.attacker, cardanofw.ChainIDVector, env.wsolTokens.DstTokenName)
		quantityPrev := env.chainTokenQuantity(t)

		request, err := env.solanaChain.BridgeRequestInstruction(env.wsolRequest(requestAmount))
		require.NoError(t, err)

		increment, err := env.solanaChain.HotWalletIncrementInstruction(
			ctx, attackerKey, programGuardsHotWalletIncrementLamports)
		require.NoError(t, err)

		sig, err := env.solanaChain.SendTopLevelInstructions(ctx, attackerKey, solana.Hash{}, request, increment)
		require.True(t, cardanofw.RejectedByMultipleProgramInstructions(err), "tx %s: %v", sig, err)

		requireNoBridging(t, wsolPrev, vectorPrev, quantityPrev)
	})

	t.Run("signed batch and bridge request", func(t *testing.T) {
		wsolPrev := env.balanceOf(t, env.attacker, cardanofw.ChainIDSolana, env.wsolTokens.SrcTokenName)
		vectorPrev := env.balanceOf(t, env.attacker, cardanofw.ChainIDVector, env.wsolTokens.DstTokenName)

		signed, restartRelayer := env.createSignedBatchWithRelayerStopped(t)

		defer func() { require.NoError(t, restartRelayer()) }()

		ed25519Ix, bridgeTxIx, err := env.solanaChain.BatchInstructions(
			ctx, env.attacker.SolanaWallet.PublicKey, signed.batch, signed.payload, signed.signaturePairs)
		require.NoError(t, err)

		request, err := env.solanaChain.BridgeRequestInstruction(env.wsolRequest(requestAmount))
		require.NoError(t, err)

		sig, err := env.solanaChain.SendTopLevelInstructions(ctx, attackerKey,
			solana.HashFromBytes(signed.payload.Blockhash[:]), ed25519Ix, bridgeTxIx, request)
		require.True(t, cardanofw.RejectedByMultipleProgramInstructions(err), "tx %s: %v", sig, err)

		// the batch was not executed: the victim is unpaid and the batch is still in progress
		require.Equal(t, signed.victimPrev, env.balanceOf(t, env.victim, cardanofw.ChainIDSolana, env.batchTokens.DstTokenName))

		status, err := env.apex.GetBatchStatus(cardanofw.ChainIDSolana, signed.batch.ID)
		require.NoError(t, err)
		require.Equal(t, cardanofw.BatchStatusInProgress, status)

		// The relayer comes back right away. The batch's blockhash lives only ~150 blocks, so the relayer
		// either executes this batch or, once its TTL passes, the bridge re-batches the transfer. Either
		// way the victim must be paid exactly once.
		require.NoError(t, restartRelayer())

		victimWant := new(big.Int).Add(signed.victimPrev, signed.amount)

		err = env.apex.WaitForExactAmount(ctx, env.victim, cardanofw.ChainIDSolana, victimWant,
			programGuardsMaxWaitTimeSec/programGuardsRetryIntervalSec, time.Second*programGuardsRetryIntervalSec,
			env.batchTokens.DstTokenName)
		require.NoError(t, err)

		// a re-batch after the TTL moves the quantity through the batch-execution-failed claim, so it is not
		// checked here; the other subtests check it
		requireNoBridging(t, wsolPrev, vectorPrev, nil)

		require.Equal(t, victimWant, env.balanceOf(t, env.victim, cardanofw.ChainIDSolana, env.batchTokens.DstTokenName))
	})

	// liveness: a regular wSOL bridging from Solana still works
	t.Run("regular bridging still works", func(t *testing.T) {
		e2ehelper.ExecuteSingleBridging(
			t, ctx, env.apex, env.attacker, env.attacker, cardanofw.ChainIDSolana, cardanofw.ChainIDVector,
			requestAmount, cardanofw.WSOLTokenID, true)
	})
}

// Test_SkylineSolana_ExpiredBatch checks that a signed batch the oracles declared failed can no longer pay.
// The signatures cover the payload, not the transaction, so anyone can submit a batch with a fresh blockhash.
// Without the signed expiry slot the attacker could execute the failed batch next to the batch that replaces
// it, and the victim would be paid twice. Like a batch past its TTL on the EVM gateway, the expired batch
// lands without paying anything and uses up its batch id, so it cannot be submitted again.
func Test_SkylineSolana_ExpiredBatch(t *testing.T) {
	if cardanofw.ShouldSkipE2RRedundantTests() {
		t.Skip()
	}

	ctx, cncl := context.WithCancel(context.Background())
	defer cncl()

	env := setupProgramGuardsEnv(t, ctx)
	defer require.True(t, env.apex.ApexBridgeProcessesRunning())

	signed, restartRelayer := env.createSignedBatchWithRelayerStopped(t)

	defer func() { require.NoError(t, restartRelayer()) }()

	// with the relayer stopped nobody executes the batch, so the oracles declare it failed once its TTL
	// passes and put the transfer into a new batch
	rebatch, _, err := env.apex.WaitForConfirmedBatch(ctx, cardanofw.ChainIDSolana, signed.batch.ID,
		env.victim.SolanaWallet.PublicKey, programGuardsMaxWaitTimeSec*time.Second)
	require.NoError(t, err)

	status, err := env.apex.GetBatchStatus(cardanofw.ChainIDSolana, signed.batch.ID)
	require.NoError(t, err)
	require.Equal(t, cardanofw.BatchStatusFailed, status)

	fmt.Printf("batch %d failed, the transfer is in batch %d\n", signed.batch.ID, rebatch.ID)

	// the attacker executes the failed batch with a fresh blockhash
	ed25519Ix, bridgeTxIx, err := env.solanaChain.BatchInstructions(
		ctx, env.attacker.SolanaWallet.PublicKey, signed.batch, signed.payload, signed.signaturePairs)
	require.NoError(t, err)

	attackerKey := env.attacker.SolanaWallet.PrivateKey.String()

	sig, err := env.solanaChain.SendTopLevelInstructions(ctx, attackerKey, solana.Hash{}, ed25519Ix, bridgeTxIx)
	require.NoError(t, err, "tx %s", sig)

	require.Equal(t, signed.victimPrev, env.balanceOf(t, env.victim, cardanofw.ChainIDSolana, env.batchTokens.DstTokenName))

	// the expired batch used up its batch id, so it cannot be submitted again
	sig, err = env.solanaChain.SendTopLevelInstructions(ctx, attackerKey, solana.Hash{}, ed25519Ix, bridgeTxIx)
	require.True(t, cardanofw.RejectedByInvalidBatchID(err), "tx %s: %v", sig, err)

	// the relayer executes the new batch: the victim is paid exactly once
	require.NoError(t, restartRelayer())

	victimWant := new(big.Int).Add(signed.victimPrev, signed.amount)

	err = env.apex.WaitForExactAmount(ctx, env.victim, cardanofw.ChainIDSolana, victimWant,
		programGuardsMaxWaitTimeSec/programGuardsRetryIntervalSec, time.Second*programGuardsRetryIntervalSec,
		env.batchTokens.DstTokenName)
	require.NoError(t, err)

	time.Sleep(programGuardsObserveWindow)

	require.Equal(t, victimWant, env.balanceOf(t, env.victim, cardanofw.ChainIDSolana, env.batchTokens.DstTokenName))
}
