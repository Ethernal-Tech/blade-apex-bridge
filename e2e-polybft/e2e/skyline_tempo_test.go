package e2e

import (
	"context"
	"encoding/hex"
	"fmt"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/0xPolygon/polygon-edge/crypto"
	"github.com/0xPolygon/polygon-edge/e2e-polybft/cardanofw"
	"github.com/0xPolygon/polygon-edge/e2e-polybft/e2ehelper"
	"github.com/0xPolygon/polygon-edge/e2e-polybft/tempofw"
	"github.com/0xPolygon/polygon-edge/jsonrpc"
	"github.com/0xPolygon/polygon-edge/txrelayer"
	"github.com/0xPolygon/polygon-edge/types"
	infrawallet "github.com/Ethernal-Tech/cardano-infrastructure/wallet"
	"github.com/stretchr/testify/require"
	"golang.org/x/sync/errgroup"
)

// Test_SkylineTempo_Startup starts the skyline bridge with a local Tempo node next to Cardano
// and checks what the startup configured on Tempo: the gateway hot wallet holds the pathUSD
// liquidity, and the gateway refuses receivers that TIP-403 policies would not let it credit.
//
// Environment: docker with the tempo-localnet image, APEX_BRIDGE_BINARY built with Tempo support.
func Test_SkylineTempo_Startup(t *testing.T) {
	const policyTokenID = uint16(60019)

	ctx, cncl := context.WithCancel(context.Background())
	defer cncl()

	tempoConfig := cardanofw.NewTempoChainConfig(true)

	apex := cardanofw.SetupAndRunSkylineBridge(
		t, ctx,
		cardanofw.WithAPIKey("test_api_key"),
		cardanofw.WithTempoConfig(tempoConfig),
		cardanofw.WithUserCnt(1),
	)

	defer require.True(t, apex.ApexBridgeProcessesRunning())

	tempo, ok := apex.GetChainMust(t, cardanofw.ChainIDTempo).(*cardanofw.TestTempoChain)
	require.True(t, ok)

	t.Run("Gateway hot wallet holds the pathUSD liquidity", func(t *testing.T) {
		balances, err := tempo.GetAddressBalance(ctx, apex.TempoInfo.NativeTokenWalletAddress.String())
		require.NoError(t, err)
		require.Equal(t, cardanofw.DfmToWei(tempoConfig.FundAmount), balances[infrawallet.AdaTokenName])
	})

	policies, err := tempofw.NewPolicies(tempo.RPCURL())
	require.NoError(t, err)

	admin := tempo.AdminKey()
	wallet := apex.TempoInfo.NativeTokenWalletAddress

	newKey := func(t *testing.T, funded bool) *crypto.ECDSAKey {
		t.Helper()

		key, err := crypto.GenerateECDSAKey()
		require.NoError(t, err)

		if funded {
			require.NoError(t, tempofw.FundAddress(ctx, tempo.RPCURL(), key.Address()))
		}

		return key
	}

	requireAllowed := func(t *testing.T, tokenID uint16, receiver types.Address, expected bool) {
		t.Helper()

		allowed, err := tempo.IsReceiverAllowed(tokenID, receiver)
		require.NoError(t, err)
		require.Equal(t, expected, allowed, "receiver %s, token %d", receiver, tokenID)
	}

	user, blocked, other := newKey(t, false), newKey(t, false), newKey(t, false)

	token, err := policies.CreateToken(admin, "Bridge Test USD", "BTUSD")
	require.NoError(t, err)
	require.NoError(t, policies.Mint(admin, token, wallet, big.NewInt(1_000_000)))
	require.NoError(t, tempo.RegisterGatewayToken(
		apex.GetChainIDsConfig(), token, policyTokenID, "Bridge Test USD", "BTUSD"))

	blacklist, err := policies.CreatePolicy(admin, tempofw.PolicyTypeBlacklist)
	require.NoError(t, err)
	require.NoError(t, policies.SetBlacklisted(admin, blacklist, blocked.Address(), true))
	require.NoError(t, policies.SetTransferPolicy(admin, token, blacklist))

	t.Run("Blacklist policy blocks its receivers", func(t *testing.T) {
		requireAllowed(t, policyTokenID, user.Address(), true)
		requireAllowed(t, policyTokenID, blocked.Address(), false)
	})

	t.Run("Compound policy checks the receiver against its recipient policy", func(t *testing.T) {
		senderBlacklist, err := policies.CreatePolicy(admin, tempofw.PolicyTypeBlacklist, other.Address())
		require.NoError(t, err)

		compound, err := policies.CreateCompoundPolicy(admin, senderBlacklist, blacklist, tempofw.AllowAllPolicyID)
		require.NoError(t, err)
		require.NoError(t, policies.SetTransferPolicy(admin, token, compound))

		// other is only blocked as a sender, so the gateway may still credit it
		requireAllowed(t, policyTokenID, other.Address(), true)
		requireAllowed(t, policyTokenID, blocked.Address(), false)
	})

	t.Run("Receive policy that would hold the transfer blocks the receiver", func(t *testing.T) {
		holder := newKey(t, true)

		requireAllowed(t, cardanofw.PathUSDTokenID, holder.Address(), true)
		require.NoError(t, policies.SetReceivePolicy(
			holder, tempofw.RejectAllSendersPolicyID, tempofw.AllowAllPolicyID, types.ZeroAddress))
		requireAllowed(t, cardanofw.PathUSDTokenID, holder.Address(), false)
	})
}

// Test_SkylineTempo_PathUSDToCardano_CPathUSDToTempo bridges pathUSD from Tempo to Cardano (cPathUSD) and back. A Tempo payout
// also shows that the relayer pays gas in pathUSD, since Tempo has no native coin.
//
// Environment: docker with the tempo-localnet image, APEX_BRIDGE_BINARY built with Tempo support.
func Test_SkylineTempo_PathUSDToCardano_CPathUSDToTempo(t *testing.T) {
	ctx, cncl := context.WithCancel(context.Background())
	defer cncl()

	apex := cardanofw.SetupAndRunSkylineBridge(
		t, ctx,
		cardanofw.WithAPIKey("test_api_key"),
		cardanofw.WithTempoConfig(cardanofw.NewTempoChainConfig(true)),
		cardanofw.WithUserCnt(1),
	)

	defer require.True(t, apex.ApexBridgeProcessesRunning())

	user := apex.Users[0]

	t.Run("Tempo to Cardano: pathUSD to cPathUSD", func(t *testing.T) {
		e2ehelper.ExecuteSingleBridging(
			t, ctx, apex, user, user, cardanofw.ChainIDTempo, cardanofw.ChainIDCardano,
			cardanofw.DfmToWei(big.NewInt(10_000_000)), cardanofw.PathUSDTokenID, true)
	})

	t.Run("Cardano to Tempo: cPathUSD to pathUSD", func(t *testing.T) {
		e2ehelper.ExecuteSingleBridging(
			t, ctx, apex, user, user, cardanofw.ChainIDCardano, cardanofw.ChainIDTempo,
			cardanofw.DfmToWei(big.NewInt(5_000_000)), cardanofw.CPathUSDTokenID, true)
	})
}

// Test_SkylineTempo_RefundsAndGatewayAdmin covers what the bridge does around a Tempo gateway that
// cannot pay out: the oracles refund a Cardano to Tempo request when the receiver is blocked or the
// gateway is paused, sendtx from a paused gateway fails, and the relayer holds a batch the gateway was
// paused after. It also runs the admin commands against Tempo: set-min-amounts in pathUSD units and
// a gateway upgrade.
//
// Environment: docker with the tempo-localnet image, APEX_BRIDGE_BINARY built with Tempo support,
// node and npx in PATH (the upgrade compiles the cloned gateway).
func Test_SkylineTempo_RefundsAndGatewayAdmin(t *testing.T) {
	ctx, cncl := context.WithCancel(context.Background())
	defer cncl()

	tempoConfig := cardanofw.NewTempoChainConfig(true)

	apex := cardanofw.SetupAndRunSkylineBridge(
		t, ctx,
		cardanofw.WithAPIKey("test_api_key"),
		cardanofw.WithTempoConfig(tempoConfig),
		cardanofw.WithUserCnt(1),
	)

	defer require.True(t, apex.ApexBridgeProcessesRunning())

	tempo, ok := apex.GetChainMust(t, cardanofw.ChainIDTempo).(*cardanofw.TestTempoChain)
	require.True(t, ok)

	user := apex.Users[0]

	t.Run("Tempo to Cardano: pathUSD to cPathUSD", func(t *testing.T) {
		e2ehelper.ExecuteSingleBridging(
			t, ctx, apex, user, user, cardanofw.ChainIDTempo, cardanofw.ChainIDCardano,
			cardanofw.DfmToWei(big.NewInt(20_000_000)), cardanofw.PathUSDTokenID, true)
	})

	t.Run("Cardano to Tempo: a receiver whose policy rejects the gateway gets a refund", func(t *testing.T) {
		policies, err := tempofw.NewPolicies(tempo.RPCURL())
		require.NoError(t, err)

		receiver := newTempoReceiver(t, ctx, tempo)
		require.NoError(t, policies.SetReceivePolicy(
			receiver.TempoWallet, tempofw.RejectAllSendersPolicyID, tempofw.AllowAllPolicyID, types.ZeroAddress))

		requireCardanoToTempoRefund(t, ctx, apex, user, receiver, cardanofw.DfmToWei(big.NewInt(3_000_000)))
	})

	t.Run("Paused gateway: sendtx fails, Cardano to Tempo is refunded, unpause restores bridging", func(t *testing.T) {
		require.NoError(t, tempo.PauseGateway())
		requireGatewayPaused(t, tempo, true)

		_, err := apex.SubmitBridgingRequest(cardanofw.SubmitBridgingRequestData{
			Context:          ctx,
			SourceChain:      cardanofw.ChainIDTempo,
			DestinationChain: cardanofw.ChainIDCardano,
			Sender:           user,
			WeiAmount:        cardanofw.DfmToWei(big.NewInt(2_000_000)),
			SrcTokenID:       cardanofw.PathUSDTokenID,
			Receivers:        []*cardanofw.TestApexUser{user},
		})
		require.Error(t, err)

		requireCardanoToTempoRefund(t, ctx, apex, user, user, cardanofw.DfmToWei(big.NewInt(3_000_000)))

		require.NoError(t, tempo.UnpauseGateway())
		requireGatewayPaused(t, tempo, false)

		e2ehelper.ExecuteSingleBridging(
			t, ctx, apex, user, user, cardanofw.ChainIDTempo, cardanofw.ChainIDCardano,
			cardanofw.DfmToWei(big.NewInt(2_000_000)), cardanofw.PathUSDTokenID, true)
	})

	t.Run("Relayer holds a batch while the gateway is paused and pays it out after unpause", func(t *testing.T) {
		const relayerIdleCheck = 30 * time.Second

		request := newCardanoToTempoRequest(t, ctx, apex, user, user, cardanofw.DfmToWei(big.NewInt(5_000_000)))

		// the oracles check the receiver while the gateway is running, so the request reaches a batch;
		// the relayer is stopped so that the gateway is paused before the batch is submitted
		require.NoError(t, apex.StopRelayer())

		request.submit(t, ctx, apex)
		request.requireBatched(t, ctx, apex)

		require.NoError(t, tempo.PauseGateway())
		requireGatewayPaused(t, tempo, true)

		nonceBefore := relayerNonce(t, tempo, apex.TempoInfo.RelayerAddress)

		require.NoError(t, apex.StartRelayer(ctx))

		time.Sleep(relayerIdleCheck)

		require.Equal(t, nonceBefore, relayerNonce(t, tempo, apex.TempoInfo.RelayerAddress),
			"the relayer sent a transaction to the paused gateway")
		require.Equal(t, request.receiverBefore,
			tokenBalance(t, ctx, apex, user, cardanofw.ChainIDTempo, request.tokensInfo.DstTokenName))

		require.NoError(t, tempo.UnpauseGateway())
		requireGatewayPaused(t, tempo, false)

		request.requireDelivered(t, ctx, apex, 100)
	})

	t.Run("set-min-amounts takes the min fee in pathUSD units", func(t *testing.T) {
		minFee := func() *big.Int {
			t.Helper()

			fee, err := tempo.MinFee()
			require.NoError(t, err)

			return fee
		}

		require.Equal(t, tempoConfig.MinBridgingFee, minFee())

		// the default min fee is an 18-decimal amount, so a 6-decimal chain must set it
		require.Error(t, tempo.SetMinAmounts(nil, tempoConfig.MinBridgingAmount,
			tempoConfig.MinTokenBridgingAmount, tempoConfig.MinOperationFee))
		require.Equal(t, tempoConfig.MinBridgingFee, minFee())

		newMinFee := new(big.Int).Mul(tempoConfig.MinBridgingFee, big.NewInt(2))

		require.NoError(t, tempo.SetMinAmounts(newMinFee, tempoConfig.MinBridgingAmount,
			tempoConfig.MinTokenBridgingAmount, tempoConfig.MinOperationFee))
		require.Equal(t, newMinFee, minFee())

		require.NoError(t, tempo.SetMinAmounts(tempoConfig.MinBridgingFee, tempoConfig.MinBridgingAmount,
			tempoConfig.MinTokenBridgingAmount, tempoConfig.MinOperationFee))
		require.Equal(t, tempoConfig.MinBridgingFee, minFee())
	})

	t.Run("Upgraded Gateway and NativeTokenWallet keep bridging", func(t *testing.T) {
		const desiredVersion = "9.9.9"

		proxies := map[string]types.Address{
			"Gateway":           apex.TempoInfo.GatewayAddress,
			"NativeTokenWallet": apex.TempoInfo.NativeTokenWalletAddress,
		}

		contracts := make([]string, 0, len(proxies))

		for name, proxy := range proxies {
			contracts = append(contracts, name+":"+proxy.String())
			require.NotEqual(t, desiredVersion, tempoContractVersion(t, tempo, proxy), name)
		}

		tmpPath := t.TempDir()
		repoPath := filepath.Join(tmpPath, "apex-evm-gateway")

		// the first upgrade clones the Tempo gateway branch
		require.NoError(t, tempo.UpgradeGatewayContracts(tmpPath, true, contracts...))

		re := regexp.MustCompile(`(function version\(\) public pure returns \(string memory\)\s*\{\s*return ")([^"]+)(";)`)

		for name := range proxies {
			solFilePath := filepath.Join(repoPath, "contracts", name+".sol")

			content, err := os.ReadFile(solFilePath)
			require.NoError(t, err)

			newContent := re.ReplaceAll(content, []byte(fmt.Sprintf("${1}%s${3}", desiredVersion)))
			require.NotEqual(t, content, newContent, "version() not found in %s", solFilePath)
			require.NoError(t, os.WriteFile(solFilePath, newContent, 0600))
		}

		compileCmd := exec.Command("npx", "hardhat", "compile")
		compileCmd.Dir = repoPath

		compileOutput, err := compileCmd.CombinedOutput()
		require.NoError(t, err, "hardhat compile failed: %s", compileOutput)

		require.NoError(t, tempo.UpgradeGatewayContracts(filepath.Join(repoPath, "artifacts"), false, contracts...))

		for name, proxy := range proxies {
			require.Equal(t, desiredVersion, tempoContractVersion(t, tempo, proxy), name)
		}

		// Tempo to Cardano goes through Gateway.withdraw, Cardano to Tempo through Gateway.deposit
		// and NativeTokenWallet paying out pathUSD
		e2ehelper.ExecuteSingleBridging(
			t, ctx, apex, user, user, cardanofw.ChainIDTempo, cardanofw.ChainIDCardano,
			cardanofw.DfmToWei(big.NewInt(2_000_000)), cardanofw.PathUSDTokenID, true)

		e2ehelper.ExecuteSingleBridging(
			t, ctx, apex, user, user, cardanofw.ChainIDCardano, cardanofw.ChainIDTempo,
			cardanofw.DfmToWei(big.NewInt(2_000_000)), cardanofw.CPathUSDTokenID, true)
	})
}

// Test_SkylineTempo_PolicyAndPauseRefunds uses its own TIP-20 as the gateway currency, so it can set
// the currency's transfer policy. It checks the refunds of requests the gateway cannot pay out: a
// receiver blocked before or after the oracles checked it, the gateway's own wallet blocked as a
// sender, and a pause that outlasts a batch. It also checks that a blocked sender cannot bridge from
// Tempo, and that a Tempo request the oracles reject is refunded on Tempo once a pause ends.
//
// Environment: docker with the tempo-localnet image, APEX_BRIDGE_BINARY built with Tempo support.
// Three subtests wait for a batch TTL (600 Tempo blocks, about 5 minutes) to expire.
func Test_SkylineTempo_PolicyAndPauseRefunds(t *testing.T) {
	const (
		// a batch that is never submitted fails once its TTL is behind the finalized block,
		// then its requests are validated again and batched or refunded
		afterFailedBatchRetries = 400 // 20 minutes at 3 s
		relayerIdleCheck        = 30 * time.Second
	)

	ctx, cncl := context.WithCancel(context.Background())
	defer cncl()

	tempoConfig := cardanofw.NewTempoChainConfig(true)
	tempoConfig.CreateCurrencyToken = true

	apex := cardanofw.SetupAndRunSkylineBridge(
		t, ctx,
		cardanofw.WithAPIKey("test_api_key"),
		cardanofw.WithTempoConfig(tempoConfig),
		cardanofw.WithUserCnt(3),
	)

	defer require.True(t, apex.ApexBridgeProcessesRunning())

	tempo, ok := apex.GetChainMust(t, cardanofw.ChainIDTempo).(*cardanofw.TestTempoChain)
	require.True(t, ok)

	policies, err := tempofw.NewPolicies(tempo.RPCURL())
	require.NoError(t, err)

	admin := tempo.AdminKey()
	user := apex.Users[0]
	amount := cardanofw.DfmToWei(big.NewInt(3_000_000))

	blacklist, err := policies.CreatePolicy(admin, tempofw.PolicyTypeBlacklist)
	require.NoError(t, err)
	require.NoError(t, tempo.SetCurrencyTransferPolicy(blacklist))

	setBlacklisted := func(t *testing.T, account types.Address, restricted bool) {
		t.Helper()

		require.NoError(t, policies.SetBlacklisted(admin, blacklist, account, restricted))
	}

	t.Run("Tempo to Cardano: every user gets cPathUSD", func(t *testing.T) {
		tokensInfo, err := apex.GetBridgingTokensInfo(
			cardanofw.ChainIDTempo, cardanofw.ChainIDCardano, cardanofw.PathUSDTokenID)
		require.NoError(t, err)

		sendAmount := cardanofw.DfmToWei(big.NewInt(20_000_000))

		_, err = apex.SubmitBridgingRequest(cardanofw.SubmitBridgingRequestData{
			Context:          ctx,
			SourceChain:      cardanofw.ChainIDTempo,
			DestinationChain: cardanofw.ChainIDCardano,
			Sender:           user,
			WeiAmount:        sendAmount,
			SrcTokenID:       cardanofw.PathUSDTokenID,
			Receivers:        apex.Users,
			TokensInfo:       tokensInfo,
		})
		require.NoError(t, err)

		for _, receiver := range apex.Users {
			require.NoError(t, apex.WaitForExactAmount(ctx, receiver, cardanofw.ChainIDCardano,
				sendAmount, 100, 3*time.Second, tokensInfo.DstTokenName))
		}
	})

	t.Run("Cardano to Tempo: a blacklisted receiver is refunded", func(t *testing.T) {
		receiver := newTempoReceiver(t, ctx, tempo)
		setBlacklisted(t, receiver.TempoAddress, true)

		requireCardanoToTempoRefund(t, ctx, apex, user, receiver, amount)
	})

	t.Run("Cardano to Tempo: receivers blocked after the oracles checked them are refunded "+
		"after the batch fails, the other request is delivered", func(t *testing.T) {
		blacklisted, holding := newTempoReceiver(t, ctx, tempo), newTempoReceiver(t, ctx, tempo)

		requests := []*cardanoToTempoRequest{
			newCardanoToTempoRequest(t, ctx, apex, apex.Users[1], blacklisted, amount),
			newCardanoToTempoRequest(t, ctx, apex, apex.Users[2], holding, amount),
			newCardanoToTempoRequest(t, ctx, apex, user, user, amount),
		}

		// the requests pass the oracles' check and reach a batch while the relayer is stopped; they
		// are sent together so that they usually share the batch
		require.NoError(t, apex.StopRelayer())

		var group errgroup.Group

		for _, request := range requests {
			group.Go(func() error { return request.send(ctx, apex) })
		}

		require.NoError(t, group.Wait())

		for _, request := range requests {
			request.requireSent(t, ctx, apex)
			request.requireBatched(t, ctx, apex)
		}

		setBlacklisted(t, blacklisted.TempoAddress, true)
		require.NoError(t, policies.SetReceivePolicy(
			holding.TempoWallet, tempofw.RejectAllSendersPolicyID, tempofw.AllowAllPolicyID, types.ZeroAddress))

		// gas estimation of the batch reverts, so the relayer sends nothing and the batch TTL expires
		require.NoError(t, apex.StartRelayer(ctx))

		requests[0].requireRefunded(t, ctx, apex, afterFailedBatchRetries)
		requests[1].requireRefunded(t, ctx, apex, afterFailedBatchRetries)
		requests[2].requireDelivered(t, ctx, apex, afterFailedBatchRetries)
	})

	t.Run("Cardano to Tempo: everything is refunded while the gateway wallet is blacklisted", func(t *testing.T) {
		setBlacklisted(t, apex.TempoInfo.NativeTokenWalletAddress, true)
		defer setBlacklisted(t, apex.TempoInfo.NativeTokenWalletAddress, false)

		requireCardanoToTempoRefund(t, ctx, apex, user, user, amount)
	})

	t.Run("Tempo to Cardano: sendtx from a blacklisted sender fails", func(t *testing.T) {
		setBlacklisted(t, user.TempoAddress, true)
		defer setBlacklisted(t, user.TempoAddress, false)

		_, err := apex.SubmitBridgingRequest(cardanofw.SubmitBridgingRequestData{
			Context:          ctx,
			SourceChain:      cardanofw.ChainIDTempo,
			DestinationChain: cardanofw.ChainIDCardano,
			Sender:           user,
			WeiAmount:        amount,
			SrcTokenID:       cardanofw.PathUSDTokenID,
			Receivers:        []*cardanofw.TestApexUser{user},
		})
		require.Error(t, err)
	})

	t.Run("Cardano to Tempo: a request batched before a pause that outlasts the batch is refunded, "+
		"fund works while paused", func(t *testing.T) {
		request := newCardanoToTempoRequest(t, ctx, apex, user, user, amount)

		require.NoError(t, apex.StopRelayer())

		request.submit(t, ctx, apex)
		request.requireBatched(t, ctx, apex)

		require.NoError(t, tempo.PauseGateway())
		requireGatewayPaused(t, tempo, true)

		defer func() {
			require.NoError(t, tempo.UnpauseGateway())
			requireGatewayPaused(t, tempo, false)
		}()

		require.NoError(t, apex.StartRelayer(ctx))

		fundAmount := big.NewInt(1_000_000)
		walletBefore := currencyBalance(t, ctx, tempo, apex.TempoInfo.NativeTokenWalletAddress)

		require.NoError(t, policies.Mint(admin, apex.TempoInfo.CurrencyTokenAddress, admin.Address(), fundAmount))
		require.NoError(t, tempo.FundGateway(fundAmount))
		require.Equal(t, new(big.Int).Add(walletBefore, cardanofw.DfmToWei(fundAmount)),
			currencyBalance(t, ctx, tempo, apex.TempoInfo.NativeTokenWalletAddress))

		request.requireRefunded(t, ctx, apex, afterFailedBatchRetries)
	})

	t.Run("Tempo to Cardano: a request the oracles reject is refunded on Tempo after a pause ends", func(t *testing.T) {
		const unregisteredChainID = 99

		fee, operationFee := tempoConfig.MinBridgingFee, tempoConfig.MinOperationFee
		sent := big.NewInt(2_000_000)

		before := currencyBalance(t, ctx, tempo, user.TempoAddress)

		// the refund batch is held while the gateway is paused and paid after unpause
		require.NoError(t, apex.StopRelayer())

		txHash, err := tempo.DirectBridgingRequest(user.TempoWallet, unregisteredChainID,
			[]cardanofw.GatewayReceiver{{
				Receiver: user.GetAddress(cardanofw.ChainIDCardano),
				Amount:   sent,
				TokenID:  cardanofw.PathUSDTokenID,
			}}, fee, operationFee)
		require.NoError(t, err)

		afterSend := new(big.Int).Sub(before,
			cardanofw.DfmToWei(new(big.Int).Add(sent, new(big.Int).Add(fee, operationFee))))
		require.Equal(t, afterSend, currencyBalance(t, ctx, tempo, user.TempoAddress))

		_, err = cardanofw.WaitForRequestStates(ctx, apex, cardanofw.ChainIDTempo, txHash, apex.Config.APIKey,
			[]string{cardanofw.BatchStateIncludedInBatch, cardanofw.BatchStateSubmittedToDestination},
			cardanofw.DefaultRequestStateTimeoutSec)
		require.NoError(t, err)

		require.NoError(t, tempo.PauseGateway())
		requireGatewayPaused(t, tempo, true)
		require.NoError(t, apex.StartRelayer(ctx))

		time.Sleep(relayerIdleCheck)
		require.Equal(t, afterSend, currencyBalance(t, ctx, tempo, user.TempoAddress))

		require.NoError(t, tempo.UnpauseGateway())
		requireGatewayPaused(t, tempo, false)

		// the refund returns the amount less the refund fee, which stays in the bridge
		require.NoError(t, apex.WaitForAmountInRange(ctx, user, cardanofw.ChainIDTempo,
			afterSend, before, 100, 3*time.Second, infrawallet.AdaTokenName))
	})
}

// Test_SkylineTempo_RefundAfterFailedRefundBatch checks the ada the bridge counts on Cardano for a
// Cardano to Tempo request whose refund batch failed after its receiver was allowed again. A refund
// claim does not count the request's ada on Cardano and a failed refund batch does not count it back,
// so the request has to stay a refund: a bridging claim retried after it would deliver the tokens
// without ever counting the ada the bridge keeps.
//
// Environment: docker with the tempo-localnet image, APEX_BRIDGE_BINARY built with Tempo support.
func Test_SkylineTempo_RefundAfterFailedRefundBatch(t *testing.T) {
	const settledRetries = 200 // 10 minutes at 3 s

	ctx, cncl := context.WithCancel(context.Background())
	defer cncl()

	tempoConfig := cardanofw.NewTempoChainConfig(true)
	tempoConfig.CreateCurrencyToken = true

	apex := cardanofw.SetupAndRunSkylineBridge(
		t, ctx,
		cardanofw.WithAPIKey("test_api_key"),
		cardanofw.WithTempoConfig(tempoConfig),
	)

	defer require.True(t, apex.ApexBridgeProcessesRunning())

	tempo, ok := apex.GetChainMust(t, cardanofw.ChainIDTempo).(*cardanofw.TestTempoChain)
	require.True(t, ok)

	policies, err := tempofw.NewPolicies(tempo.RPCURL())
	require.NoError(t, err)

	admin := tempo.AdminKey()
	user := apex.Users[0]
	amount := cardanofw.DfmToWei(big.NewInt(3_000_000))

	blacklist, err := policies.CreatePolicy(admin, tempofw.PolicyTypeBlacklist)
	require.NoError(t, err)
	require.NoError(t, tempo.SetCurrencyTransferPolicy(blacklist))

	setBlacklisted := func(t *testing.T, account types.Address, restricted bool) {
		t.Helper()

		require.NoError(t, policies.SetBlacklisted(admin, blacklist, account, restricted))
	}

	cardanoQuantity := func(t *testing.T) *big.Int {
		t.Helper()

		quantity, err := apex.GetChainTokenQuantity(cardanofw.ChainIDCardano)
		require.NoError(t, err)

		return quantity
	}

	// the ada the bridge counts on Cardano for a delivered and for a refunded request
	var deliveredCredit, refundedCredit *big.Int

	t.Run("Tempo to Cardano: the user gets cPathUSD", func(t *testing.T) {
		tokensInfo, err := apex.GetBridgingTokensInfo(
			cardanofw.ChainIDTempo, cardanofw.ChainIDCardano, cardanofw.PathUSDTokenID)
		require.NoError(t, err)

		sendAmount := cardanofw.DfmToWei(big.NewInt(20_000_000))

		_, err = apex.SubmitBridgingRequest(cardanofw.SubmitBridgingRequestData{
			Context:          ctx,
			SourceChain:      cardanofw.ChainIDTempo,
			DestinationChain: cardanofw.ChainIDCardano,
			Sender:           user,
			WeiAmount:        sendAmount,
			SrcTokenID:       cardanofw.PathUSDTokenID,
			Receivers:        []*cardanofw.TestApexUser{user},
			TokensInfo:       tokensInfo,
		})
		require.NoError(t, err)

		require.NoError(t, apex.WaitForExactAmount(ctx, user, cardanofw.ChainIDCardano,
			sendAmount, 100, 3*time.Second, tokensInfo.DstTokenName))
	})

	t.Run("Cardano to Tempo: a delivered request counts its ada on Cardano", func(t *testing.T) {
		before := cardanoQuantity(t)

		request := newCardanoToTempoRequest(t, ctx, apex, user, newTempoReceiver(t, ctx, tempo), amount)
		request.submit(t, ctx, apex)
		request.requireDelivered(t, ctx, apex, settledRetries)

		deliveredCredit = new(big.Int).Sub(cardanoQuantity(t), before)
		require.Positive(t, deliveredCredit.Sign())
	})

	t.Run("Cardano to Tempo: a refunded request counts no ada on Cardano", func(t *testing.T) {
		before := cardanoQuantity(t)

		receiver := newTempoReceiver(t, ctx, tempo)
		setBlacklisted(t, receiver.TempoAddress, true)

		requireCardanoToTempoRefund(t, ctx, apex, user, receiver, amount)

		refundedCredit = new(big.Int).Sub(cardanoQuantity(t), before)
	})

	t.Run("Cardano to Tempo: a request whose refund batch failed stays a refund "+
		"after its receiver is allowed again", func(t *testing.T) {
		require.NotNil(t, deliveredCredit)
		require.NotNil(t, refundedCredit)

		before := cardanoQuantity(t)

		receiver := newTempoReceiver(t, ctx, tempo)
		setBlacklisted(t, receiver.TempoAddress, true)

		request := newCardanoToTempoRequest(t, ctx, apex, user, receiver, amount)

		// the oracles refund the request, and its refund batch is never submitted
		require.NoError(t, apex.StopRelayer())

		request.submit(t, ctx, apex)
		request.requireBatched(t, ctx, apex)

		setBlacklisted(t, receiver.TempoAddress, false)

		// the refund batch fails once its TTL passes, and the request is batched again
		_, timeout := cardanofw.WaitForBatchState(
			ctx, apex, cardanofw.ChainIDCardano, request.txHash, apex.Config.APIKey, false, true,
			cardanofw.BatchStateIncludedInBatch, cardanofw.BatchStateSubmittedToDestination)
		require.False(t, timeout)

		require.NoError(t, apex.StartRelayer(ctx))

		_, err := cardanofw.WaitForRequestStates(ctx, apex, cardanofw.ChainIDCardano, request.txHash,
			apex.Config.APIKey, []string{cardanofw.BatchStateExecuted}, cardanofw.DefaultRequestStateTimeoutSec)
		require.NoError(t, err)

		credit := new(big.Int).Sub(cardanoQuantity(t), before)
		delivered := tokenBalance(t, ctx, apex, receiver, cardanofw.ChainIDTempo, request.tokensInfo.DstTokenName).
			Cmp(request.receiverBefore) != 0

		if delivered {
			require.Equal(t, deliveredCredit, credit,
				"the request was delivered, but the bridge did not count its ada on Cardano")
		} else {
			require.Equal(t, refundedCredit, credit)
		}

		require.False(t, delivered, "the request was delivered after its refund was claimed")
		request.requireRefunded(t, ctx, apex, settledRetries)
	})
}

func currencyBalance(
	t *testing.T, ctx context.Context, tempo *cardanofw.TestTempoChain, addr types.Address,
) *big.Int {
	t.Helper()

	balances, err := tempo.GetAddressBalance(ctx, addr.String())
	require.NoError(t, err)

	return balances[infrawallet.AdaTokenName]
}

// requireCardanoToTempoRefund sends cPathUSD from Cardano to Tempo and checks that the oracles refund
// it: the sender gets every cPathUSD back on Cardano and the receiver gets nothing on Tempo
func requireCardanoToTempoRefund(
	t *testing.T, ctx context.Context, apex *cardanofw.ApexSystem, sender, receiver *cardanofw.TestApexUser,
	amount *big.Int,
) {
	t.Helper()

	request := newCardanoToTempoRequest(t, ctx, apex, sender, receiver, amount)
	request.submit(t, ctx, apex)
	request.requireRefunded(t, ctx, apex, 100)
}

// cardanoToTempoRequest is a cPathUSD transfer from Cardano to Tempo with the balances before it
type cardanoToTempoRequest struct {
	sender, receiver *cardanofw.TestApexUser
	amount           *big.Int
	tokensInfo       *cardanofw.BridgingTokensInfo
	senderBefore     *big.Int
	receiverBefore   *big.Int
	txHash           string
}

func newCardanoToTempoRequest(
	t *testing.T, ctx context.Context, apex *cardanofw.ApexSystem, sender, receiver *cardanofw.TestApexUser,
	amount *big.Int,
) *cardanoToTempoRequest {
	t.Helper()

	tokensInfo, err := apex.GetBridgingTokensInfo(
		cardanofw.ChainIDCardano, cardanofw.ChainIDTempo, cardanofw.CPathUSDTokenID)
	require.NoError(t, err)

	return &cardanoToTempoRequest{
		sender:         sender,
		receiver:       receiver,
		amount:         amount,
		tokensInfo:     tokensInfo,
		senderBefore:   tokenBalance(t, ctx, apex, sender, cardanofw.ChainIDCardano, tokensInfo.SrcTokenName),
		receiverBefore: tokenBalance(t, ctx, apex, receiver, cardanofw.ChainIDTempo, tokensInfo.DstTokenName),
	}
}

// send submits the request and returns its error instead of failing the test, so that it can run
// in a goroutine
func (r *cardanoToTempoRequest) send(ctx context.Context, apex *cardanofw.ApexSystem) (err error) {
	r.txHash, err = apex.SubmitBridgingRequest(cardanofw.SubmitBridgingRequestData{
		Context:          ctx,
		SourceChain:      cardanofw.ChainIDCardano,
		DestinationChain: cardanofw.ChainIDTempo,
		Sender:           r.sender,
		WeiAmount:        r.amount,
		SrcTokenID:       cardanofw.CPathUSDTokenID,
		Receivers:        []*cardanofw.TestApexUser{r.receiver},
		TokensInfo:       r.tokensInfo,
	})

	return err
}

// submit sends the request and waits for the sent cPathUSD to leave the sender, so that a restored
// balance later is the refund
func (r *cardanoToTempoRequest) submit(t *testing.T, ctx context.Context, apex *cardanofw.ApexSystem) {
	t.Helper()

	require.NoError(t, r.send(ctx, apex))
	r.requireSent(t, ctx, apex)
}

func (r *cardanoToTempoRequest) requireSent(t *testing.T, ctx context.Context, apex *cardanofw.ApexSystem) {
	t.Helper()

	fmt.Printf("Tx sent. hash: %s\n", r.txHash)

	afterSend := new(big.Int).Sub(r.senderBefore, r.amount)

	_, err := apex.WaitForAmount(ctx, r.sender, cardanofw.ChainIDCardano, func(val *big.Int) bool {
		return val.Cmp(afterSend) == 0
	}, 30, 2*time.Second, r.tokensInfo.SrcTokenName)
	require.NoError(t, err)
}

// requireBatched waits until the request is in a batch the validators signed
func (r *cardanoToTempoRequest) requireBatched(t *testing.T, ctx context.Context, apex *cardanofw.ApexSystem) {
	t.Helper()

	// with the relayer stopped, the validators move a confirmed batch's requests on to
	// SubmittedToDestination, sometimes between two polls of IncludedInBatch
	_, err := cardanofw.WaitForRequestStates(ctx, apex, cardanofw.ChainIDCardano, r.txHash, apex.Config.APIKey,
		[]string{cardanofw.BatchStateIncludedInBatch, cardanofw.BatchStateSubmittedToDestination},
		cardanofw.DefaultRequestStateTimeoutSec)
	require.NoError(t, err)
}

// requireRefunded waits for the sender to get every cPathUSD back (the refund fee is paid in ada)
// and checks that the receiver got nothing
func (r *cardanoToTempoRequest) requireRefunded(
	t *testing.T, ctx context.Context, apex *cardanofw.ApexSystem, numRetries int,
) {
	t.Helper()

	require.NoError(t, apex.WaitForExactAmount(ctx, r.sender, cardanofw.ChainIDCardano,
		r.senderBefore, numRetries, 3*time.Second, r.tokensInfo.SrcTokenName))
	require.Equal(t, r.receiverBefore,
		tokenBalance(t, ctx, apex, r.receiver, cardanofw.ChainIDTempo, r.tokensInfo.DstTokenName))
}

func (r *cardanoToTempoRequest) requireDelivered(
	t *testing.T, ctx context.Context, apex *cardanofw.ApexSystem, numRetries int,
) {
	t.Helper()

	require.NoError(t, apex.WaitForExactAmount(ctx, r.receiver, cardanofw.ChainIDTempo,
		new(big.Int).Add(r.receiverBefore, r.amount), numRetries, 3*time.Second, r.tokensInfo.DstTokenName))
}

// newTempoReceiver returns a user with only a Tempo wallet, funded with pathUSD for gas
func newTempoReceiver(t *testing.T, ctx context.Context, tempo *cardanofw.TestTempoChain) *cardanofw.TestApexUser {
	t.Helper()

	key, err := crypto.GenerateECDSAKey()
	require.NoError(t, err)
	require.NoError(t, tempofw.FundAddress(ctx, tempo.RPCURL(), key.Address()))

	return &cardanofw.TestApexUser{HasTempoWallet: true, TempoWallet: key, TempoAddress: key.Address()}
}

func requireGatewayPaused(t *testing.T, tempo *cardanofw.TestTempoChain, expected bool) {
	t.Helper()

	paused, err := tempo.IsGatewayPaused()
	require.NoError(t, err)
	require.Equal(t, expected, paused)
}

func tokenBalance(
	t *testing.T, ctx context.Context, apex *cardanofw.ApexSystem, user *cardanofw.TestApexUser,
	chainID cardanofw.ChainID, tokenName string,
) *big.Int {
	t.Helper()

	balances, err := apex.GetBalanceWithTokenName(ctx, user, chainID, tokenName)
	require.NoError(t, err)

	return cardanofw.SetOrDefault(balances[tokenName], big.NewInt(0))
}

func relayerNonce(t *testing.T, tempo *cardanofw.TestTempoChain, relayer types.Address) uint64 {
	t.Helper()

	rpc, err := tempo.JSONRPC()
	require.NoError(t, err)

	nonce, err := rpc.GetNonce(relayer, jsonrpc.LatestBlockNumberOrHash)
	require.NoError(t, err)

	return nonce
}

func tempoContractVersion(t *testing.T, tempo *cardanofw.TestTempoChain, contract types.Address) string {
	t.Helper()

	rpc, err := tempo.JSONRPC()
	require.NoError(t, err)

	relayer, err := txrelayer.NewTxRelayer(txrelayer.WithClient(rpc))
	require.NoError(t, err)

	input, err := gatewayVersionMethod.Encode([]any{})
	require.NoError(t, err)

	response, err := relayer.Call(types.ZeroAddress, contract, input)
	require.NoError(t, err)

	out, err := hex.DecodeString(strings.TrimPrefix(response, "0x"))
	require.NoError(t, err)

	decoded, err := gatewayVersionMethod.Outputs.Decode(out)
	require.NoError(t, err)

	values, ok := decoded.(map[string]any)
	require.True(t, ok)

	version, ok := values["0"].(string)
	require.True(t, ok)

	return version
}
