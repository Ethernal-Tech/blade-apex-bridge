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

		key, err := crypto.GenerateECDSAKey()
		require.NoError(t, err)
		require.NoError(t, tempofw.FundAddress(ctx, tempo.RPCURL(), key.Address()))
		require.NoError(t, policies.SetReceivePolicy(
			key, tempofw.RejectAllSendersPolicyID, tempofw.AllowAllPolicyID, types.ZeroAddress))

		receiver := &cardanofw.TestApexUser{HasTempoWallet: true, TempoWallet: key, TempoAddress: key.Address()}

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

		sendAmount := cardanofw.DfmToWei(big.NewInt(5_000_000))

		tokensInfo, err := apex.GetBridgingTokensInfo(
			cardanofw.ChainIDCardano, cardanofw.ChainIDTempo, cardanofw.CPathUSDTokenID)
		require.NoError(t, err)

		receiverBefore := tokenBalance(t, ctx, apex, user, cardanofw.ChainIDTempo, tokensInfo.DstTokenName)

		// the oracles check the receiver while the gateway is running, so the request reaches a batch;
		// the relayer is stopped so that the gateway is paused before the batch is submitted
		require.NoError(t, apex.StopRelayer())

		txHash, err := apex.SubmitBridgingRequest(cardanofw.SubmitBridgingRequestData{
			Context:          ctx,
			SourceChain:      cardanofw.ChainIDCardano,
			DestinationChain: cardanofw.ChainIDTempo,
			Sender:           user,
			WeiAmount:        sendAmount,
			SrcTokenID:       cardanofw.CPathUSDTokenID,
			Receivers:        []*cardanofw.TestApexUser{user},
			TokensInfo:       tokensInfo,
		})
		require.NoError(t, err)

		// with the relayer stopped, the validators move a confirmed batch's requests on to
		// SubmittedToDestination, sometimes between two polls of IncludedInBatch
		_, err = cardanofw.WaitForRequestStates(ctx, apex, cardanofw.ChainIDCardano, txHash, apex.Config.APIKey,
			[]string{cardanofw.BatchStateIncludedInBatch, cardanofw.BatchStateSubmittedToDestination},
			cardanofw.DefaultRequestStateTimeoutSec)
		require.NoError(t, err)

		require.NoError(t, tempo.PauseGateway())
		requireGatewayPaused(t, tempo, true)

		nonceBefore := relayerNonce(t, tempo, apex.TempoInfo.RelayerAddress)

		require.NoError(t, apex.StartRelayer(ctx))

		time.Sleep(relayerIdleCheck)

		require.Equal(t, nonceBefore, relayerNonce(t, tempo, apex.TempoInfo.RelayerAddress),
			"the relayer sent a transaction to the paused gateway")
		require.Equal(t, receiverBefore,
			tokenBalance(t, ctx, apex, user, cardanofw.ChainIDTempo, tokensInfo.DstTokenName))

		require.NoError(t, tempo.UnpauseGateway())
		requireGatewayPaused(t, tempo, false)

		require.NoError(t, apex.WaitForExactAmount(ctx, user, cardanofw.ChainIDTempo,
			new(big.Int).Add(receiverBefore, sendAmount), 60, 5*time.Second, tokensInfo.DstTokenName))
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

// requireCardanoToTempoRefund sends cPathUSD from Cardano to Tempo and checks that the oracles refund
// it: the sender gets every cPathUSD back on Cardano and the receiver gets nothing on Tempo
func requireCardanoToTempoRefund(
	t *testing.T, ctx context.Context, apex *cardanofw.ApexSystem, sender, receiver *cardanofw.TestApexUser,
	amount *big.Int,
) {
	t.Helper()

	tokensInfo, err := apex.GetBridgingTokensInfo(
		cardanofw.ChainIDCardano, cardanofw.ChainIDTempo, cardanofw.CPathUSDTokenID)
	require.NoError(t, err)

	senderBefore := tokenBalance(t, ctx, apex, sender, cardanofw.ChainIDCardano, tokensInfo.SrcTokenName)
	receiverBefore := tokenBalance(t, ctx, apex, receiver, cardanofw.ChainIDTempo, tokensInfo.DstTokenName)

	txHash, err := apex.SubmitBridgingRequest(cardanofw.SubmitBridgingRequestData{
		Context:          ctx,
		SourceChain:      cardanofw.ChainIDCardano,
		DestinationChain: cardanofw.ChainIDTempo,
		Sender:           sender,
		WeiAmount:        amount,
		SrcTokenID:       cardanofw.CPathUSDTokenID,
		Receivers:        []*cardanofw.TestApexUser{receiver},
		TokensInfo:       tokensInfo,
	})
	require.NoError(t, err)

	fmt.Printf("Tx sent. hash: %s\n", txHash)

	// wait for the sent amount to leave first, so that the restored balance below is the refund
	afterSend := new(big.Int).Sub(senderBefore, amount)

	_, err = apex.WaitForAmount(ctx, sender, cardanofw.ChainIDCardano, func(val *big.Int) bool {
		return val.Cmp(afterSend) == 0
	}, 30, 2*time.Second, tokensInfo.SrcTokenName)
	require.NoError(t, err)

	// the refund returns every cPathUSD, its fee is paid in ada
	require.NoError(t, apex.WaitForExactAmount(ctx, sender, cardanofw.ChainIDCardano,
		senderBefore, 100, 3*time.Second, tokensInfo.SrcTokenName))
	require.Equal(t, receiverBefore, tokenBalance(t, ctx, apex, receiver, cardanofw.ChainIDTempo, tokensInfo.DstTokenName))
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
