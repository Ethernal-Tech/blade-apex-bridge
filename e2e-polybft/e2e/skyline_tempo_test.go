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
	"github.com/Ethernal-Tech/ethgo/abi"
	"github.com/stretchr/testify/require"
)

// tempoFeeManagerAddress is a Tempo protocol address (precompile) that the gateway never credits
var tempoFeeManagerAddress = types.StringToAddress("0xfeec000000000000000000000000000000000000")

var erc20DecimalsMethod = abi.MustNewMethod("function decimals() view returns (uint8)")

// Test_SkylineTempo_Startup starts the skyline bridge with a local Tempo node and checks what the
// startup configured on Tempo: the gateway hot wallet holds the currency the relayer fees are paid
// from, tAP3X is a 6-decimal token, and the gateway refuses receivers it could not credit.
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

	t.Run("Gateway hot wallet holds the pathUSD fee pool", func(t *testing.T) {
		balances, err := tempo.GetAddressBalance(ctx, apex.TempoInfo.NativeTokenWalletAddress.String())
		require.NoError(t, err)
		require.Equal(t, cardanofw.DfmToWei(tempoConfig.FundAmount), balances[infrawallet.AdaTokenName])
	})

	t.Run("tAP3X has the 6 decimals of the Tempo chain", func(t *testing.T) {
		token := types.StringToAddress(apex.TempoInfo.Tokens[cardanofw.TAP3XTokenID].ChainSpecific)
		require.NotEqual(t, types.ZeroAddress, token)

		decimals, ok := tempoCall(t, tempo, token, erc20DecimalsMethod).(uint8)
		require.True(t, ok)
		require.Equal(t, uint8(tempofw.Decimals), decimals)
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

	t.Run("tAP3X is credited to accounts, not to TIP-20 tokens or protocol addresses", func(t *testing.T) {
		requireAllowed(t, cardanofw.TAP3XTokenID, user.Address(), true)
		requireAllowed(t, cardanofw.TAP3XTokenID, tempofw.PathUSDAddress, false)
		requireAllowed(t, cardanofw.TAP3XTokenID, tempoFeeManagerAddress, false)
	})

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

	t.Run("Receive policy blocks the receiver for TIP-20 tokens only", func(t *testing.T) {
		holder := newKey(t, true)

		requireAllowed(t, cardanofw.PathUSDTokenID, holder.Address(), true)
		require.NoError(t, policies.SetReceivePolicy(
			holder, tempofw.RejectAllSendersPolicyID, tempofw.AllowAllPolicyID, types.ZeroAddress))
		requireAllowed(t, cardanofw.PathUSDTokenID, holder.Address(), false)

		// tAP3X is not a TIP-20 token, so receive policies do not apply to it
		requireAllowed(t, cardanofw.TAP3XTokenID, holder.Address(), true)
	})
}

// Test_SkylineTempo_AP3XBridging bridges AP3X from Vector, Prime and Nexus to tAP3X on Tempo and back.
// The bridging fee of a Tempo request stays in the gateway hot wallet, and the relayer fee of a
// Tempo batch is paid from it, both in the currency, since Tempo has no native coin.
//
// Environment: docker with the tempo-localnet image, APEX_BRIDGE_BINARY built with Tempo support.
func Test_SkylineTempo_AP3XBridging(t *testing.T) {
	ctx, cncl := context.WithCancel(context.Background())
	defer cncl()

	tempoConfig := cardanofw.NewTempoChainConfig(true)
	// the production currency: since the T13 upgrade an account without pathUSD pays gas with it
	tempoConfig.OUSDCurrency = true

	apex := cardanofw.SetupAndRunSkylineBridge(
		t, ctx,
		cardanofw.WithAPIKey("test_api_key"),
		cardanofw.WithTempoConfig(tempoConfig),
		// Nexus brings the Vector <-> Nexus USDT direction, so Vector has to mint USDT
		cardanofw.WithVectorConfig(
			cardanofw.NewVectorChainConfig(map[uint16]string{cardanofw.USDTTokenID: cardanofw.USDTTokenName})),
		cardanofw.WithNexusEnabled(true),
		cardanofw.WithUserCnt(1),
	)

	defer require.True(t, apex.ApexBridgeProcessesRunning())

	tempo, ok := apex.GetChainMust(t, cardanofw.ChainIDTempo).(*cardanofw.TestTempoChain)
	require.True(t, ok)

	user := apex.Users[0]
	wallet := apex.TempoInfo.NativeTokenWalletAddress
	amount := cardanofw.DfmToWei(big.NewInt(10_000_000))

	for _, chainID := range []cardanofw.ChainID{cardanofw.ChainIDVector, cardanofw.ChainIDPrime, cardanofw.ChainIDNexus} {
		t.Run(fmt.Sprintf("%s to Tempo: AP3X to tAP3X, the relayer fee is paid from the hot wallet", chainID),
			func(t *testing.T) {
				walletBefore := currencyBalance(t, ctx, tempo, wallet)

				e2ehelper.ExecuteSingleBridging(
					t, ctx, apex, user, user, chainID, cardanofw.ChainIDTempo, amount, cardanofw.AP3XTokenID, true)

				require.Equal(t, new(big.Int).Sub(walletBefore, cardanofw.DfmToWei(tempoConfig.FeeAddrBridging)),
					currencyBalance(t, ctx, tempo, wallet))
			})

		t.Run(fmt.Sprintf("Tempo to %s: tAP3X to AP3X, the bridging fee stays in the hot wallet", chainID),
			func(t *testing.T) {
				walletBefore := currencyBalance(t, ctx, tempo, wallet)

				e2ehelper.ExecuteSingleBridging(
					t, ctx, apex, user, user, cardanofw.ChainIDTempo, chainID,
					new(big.Int).Div(amount, big.NewInt(2)), cardanofw.TAP3XTokenID, true)

				require.Equal(t, new(big.Int).Add(walletBefore, cardanofw.DfmToWei(tempoConfig.MinBridgingFee)),
					currencyBalance(t, ctx, tempo, wallet))
			})
	}

	t.Run("An account holding only OUSD bridges tAP3X back and pays gas with OUSD", func(t *testing.T) {
		key, err := crypto.GenerateECDSAKey()
		require.NoError(t, err)

		ousdOnly := &cardanofw.TestApexUser{HasTempoWallet: true, TempoWallet: key, TempoAddress: key.Address()}

		require.NoError(t, tempo.TransferCurrency(user.TempoWallet, key.Address(), big.NewInt(10_000_000)))

		e2ehelper.ExecuteSingleBridging(
			t, ctx, apex, user, ousdOnly, cardanofw.ChainIDVector, cardanofw.ChainIDTempo, amount,
			cardanofw.AP3XTokenID, true)

		e2ehelper.ExecuteSingleBridging(
			t, ctx, apex, ousdOnly, user, cardanofw.ChainIDTempo, cardanofw.ChainIDVector,
			new(big.Int).Div(amount, big.NewInt(2)), cardanofw.TAP3XTokenID, true)

		pathUSD := tempofw.PathUSDAddress.String()

		balances, err := tempo.GetAddressBalanceWithTokenName(ctx, key.Address().String(), pathUSD)
		require.NoError(t, err)
		require.Zero(t, balances[pathUSD].Sign(), "the account got pathUSD")
	})

	t.Run("Six requests to Tempo at once fill two batches and are all delivered", func(t *testing.T) {
		e2ehelper.ExecuteBridgingWaitAfterSubmits(
			t, ctx, apex, 6, user, cardanofw.ChainIDVector, cardanofw.ChainIDTempo,
			cardanofw.DfmToWei(big.NewInt(1_000_000)), cardanofw.AP3XTokenID)
	})

	t.Run("Relayer without its fee token holds the batch and pays it out once funded", func(t *testing.T) {
		const relayerIdleCheck = 30 * time.Second

		require.NoError(t, tempo.DrainRelayerFeeToken())

		request := newToTempoRequest(
			t, ctx, apex, cardanofw.ChainIDVector, user, user, cardanofw.DfmToWei(big.NewInt(5_000_000)))
		request.submit(t, ctx, apex)
		request.requireBatched(t, ctx, apex)

		nonceBefore := relayerNonce(t, tempo, apex.TempoInfo.RelayerAddress)

		time.Sleep(relayerIdleCheck)

		require.Equal(t, nonceBefore, relayerNonce(t, tempo, apex.TempoInfo.RelayerAddress),
			"the relayer sent a transaction without its fee token")
		require.Equal(t, request.receiverBefore,
			tokenBalance(t, ctx, apex, user, cardanofw.ChainIDTempo, request.tokensInfo.DstTokenName))

		require.NoError(t, tempo.FundRelayer(ctx))
		request.requireDelivered(t, ctx, apex, 100)
	})
}

// Test_SkylineTempo_CurrencyBridging bridges the Tempo currency to Cardano and back (pathUSD <->
// cPathUSD). Production bridges only AP3X to Tempo for now, but bridging the currency stays supported
// and is enabled by configuration (TempoConfig.BridgeCurrency), so this keeps it covered.
func Test_SkylineTempo_CurrencyBridging(t *testing.T) {
	ctx, cncl := context.WithCancel(context.Background())
	defer cncl()

	tempoConfig := cardanofw.NewTempoChainConfig(true)
	tempoConfig.BridgeCurrency = true

	apex := cardanofw.SetupAndRunSkylineBridge(
		t, ctx,
		cardanofw.WithAPIKey("test_api_key"),
		cardanofw.WithTempoConfig(tempoConfig),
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

	t.Run("Prime to Tempo and back: AP3X to tAP3X next to the currency", func(t *testing.T) {
		amount := cardanofw.DfmToWei(big.NewInt(10_000_000))

		e2ehelper.ExecuteSingleBridging(
			t, ctx, apex, user, user, cardanofw.ChainIDPrime, cardanofw.ChainIDTempo,
			amount, cardanofw.AP3XTokenID, true)

		e2ehelper.ExecuteSingleBridging(
			t, ctx, apex, user, user, cardanofw.ChainIDTempo, cardanofw.ChainIDPrime,
			new(big.Int).Div(amount, big.NewInt(2)), cardanofw.TAP3XTokenID, true)
	})
}

// Test_SkylineTempo_RefundsAndGatewayAdmin covers what the bridge does around a Tempo gateway that
// cannot pay out: the oracles refund a Vector to Tempo request when the receiver cannot be credited or
// the gateway is paused, sendtx from a paused gateway fails, and the relayer holds a batch the gateway
// was paused after. It also runs the admin commands against Tempo: set-min-amounts in currency units
// and a gateway upgrade.
//
// Environment: docker with the tempo-localnet image, APEX_BRIDGE_BINARY built with Tempo support,
// node and npx in PATH (the upgrade compiles the gateway). With TEMPO_GATEWAY_DIR set, the upgrade
// compiles a copy of that checkout instead of a clone of the Tempo gateway branch.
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
	amount := cardanofw.DfmToWei(big.NewInt(3_000_000))

	t.Run("Vector to Tempo: AP3X to tAP3X", func(t *testing.T) {
		e2ehelper.ExecuteSingleBridging(
			t, ctx, apex, user, user, cardanofw.ChainIDVector, cardanofw.ChainIDTempo,
			cardanofw.DfmToWei(big.NewInt(20_000_000)), cardanofw.AP3XTokenID, true)
	})

	t.Run("Vector to Tempo: a receiver the gateway cannot credit gets a refund", func(t *testing.T) {
		requireToTempoRefund(t, ctx, apex, cardanofw.ChainIDVector, user, tempoAddressUser(tempoFeeManagerAddress), amount)
	})

	t.Run("Paused gateway: sendtx fails, Vector to Tempo is refunded, unpause restores bridging", func(t *testing.T) {
		require.NoError(t, tempo.PauseGateway())
		requireGatewayPaused(t, tempo, true)

		_, err := apex.SubmitBridgingRequest(cardanofw.SubmitBridgingRequestData{
			Context:          ctx,
			SourceChain:      cardanofw.ChainIDTempo,
			DestinationChain: cardanofw.ChainIDVector,
			Sender:           user,
			WeiAmount:        cardanofw.DfmToWei(big.NewInt(2_000_000)),
			SrcTokenID:       cardanofw.TAP3XTokenID,
			Receivers:        []*cardanofw.TestApexUser{user},
		})
		require.Error(t, err)

		requireToTempoRefund(t, ctx, apex, cardanofw.ChainIDVector, user, user, amount)

		require.NoError(t, tempo.UnpauseGateway())
		requireGatewayPaused(t, tempo, false)

		e2ehelper.ExecuteSingleBridging(
			t, ctx, apex, user, user, cardanofw.ChainIDTempo, cardanofw.ChainIDVector,
			cardanofw.DfmToWei(big.NewInt(2_000_000)), cardanofw.TAP3XTokenID, true)
	})

	t.Run("Relayer holds a batch while the gateway is paused and pays it out after unpause", func(t *testing.T) {
		const relayerIdleCheck = 30 * time.Second

		request := newToTempoRequest(
			t, ctx, apex, cardanofw.ChainIDVector, user, user, cardanofw.DfmToWei(big.NewInt(5_000_000)))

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

	t.Run("set-min-amounts takes the min fee in currency units", func(t *testing.T) {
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

		if gatewayDir := os.Getenv(cardanofw.TempoGatewayDirEnv); gatewayDir != "" {
			copyGatewayCheckout(t, gatewayDir, repoPath)
		} else {
			// the first upgrade clones the Tempo gateway branch
			require.NoError(t, tempo.UpgradeGatewayContracts(tmpPath, true, contracts...))
		}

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

		// Tempo to Vector goes through Gateway.withdraw and NativeTokenWallet burning tAP3X, Vector to
		// Tempo through Gateway.deposit and NativeTokenWallet minting tAP3X and paying the relayer fee
		e2ehelper.ExecuteSingleBridging(
			t, ctx, apex, user, user, cardanofw.ChainIDTempo, cardanofw.ChainIDVector,
			cardanofw.DfmToWei(big.NewInt(2_000_000)), cardanofw.TAP3XTokenID, true)

		e2ehelper.ExecuteSingleBridging(
			t, ctx, apex, user, user, cardanofw.ChainIDVector, cardanofw.ChainIDTempo,
			cardanofw.DfmToWei(big.NewInt(2_000_000)), cardanofw.AP3XTokenID, true)
	})
}

// Test_SkylineTempo_PolicyAndPauseRefunds uses its own TIP-20 as the gateway currency, so it can set
// the currency's transfer policy. tAP3X is not a TIP-20 token, so the policy blocks only the fees:
// a blocked sender cannot pay the bridging fee, and while the gateway wallet is blocked it cannot pay
// the relayer fee, so the oracles refund requests to Tempo. It also checks the refund of a request batched before a pause that outlasts the batch, and
// that a Tempo request the oracles reject is refunded on Tempo once a pause ends.
//
// Environment: docker with the tempo-localnet image, APEX_BRIDGE_BINARY built with Tempo support.
// Two subtests wait for a batch TTL (600 Tempo blocks, about 5 minutes) to expire.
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
		cardanofw.WithUserCnt(1),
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

	t.Run("Vector to Tempo: the user gets tAP3X", func(t *testing.T) {
		e2ehelper.ExecuteSingleBridging(
			t, ctx, apex, user, user, cardanofw.ChainIDVector, cardanofw.ChainIDTempo,
			cardanofw.DfmToWei(big.NewInt(20_000_000)), cardanofw.AP3XTokenID, true)
	})

	t.Run("Vector to Tempo: a blacklisted receiver still gets tAP3X", func(t *testing.T) {
		receiver := newTempoReceiver(t, ctx, tempo)
		setBlacklisted(t, receiver.TempoAddress, true)

		request := newToTempoRequest(t, ctx, apex, cardanofw.ChainIDVector, user, receiver, amount)
		request.submit(t, ctx, apex)
		request.requireDelivered(t, ctx, apex, 100)
	})

	t.Run("Vector to Tempo: a request is refunded while the gateway wallet is blacklisted", func(t *testing.T) {
		setBlacklisted(t, apex.TempoInfo.NativeTokenWalletAddress, true)
		defer setBlacklisted(t, apex.TempoInfo.NativeTokenWalletAddress, false)

		// the wallet could not pay the relayer fee of the batch in the currency
		requireToTempoRefund(t, ctx, apex, cardanofw.ChainIDVector, user, user, amount)
	})

	t.Run("Tempo to Vector: sendtx from a blacklisted sender fails", func(t *testing.T) {
		setBlacklisted(t, user.TempoAddress, true)
		defer setBlacklisted(t, user.TempoAddress, false)

		_, err := apex.SubmitBridgingRequest(cardanofw.SubmitBridgingRequestData{
			Context:          ctx,
			SourceChain:      cardanofw.ChainIDTempo,
			DestinationChain: cardanofw.ChainIDVector,
			Sender:           user,
			WeiAmount:        amount,
			SrcTokenID:       cardanofw.TAP3XTokenID,
			Receivers:        []*cardanofw.TestApexUser{user},
		})
		require.Error(t, err)
	})

	t.Run("Vector to Tempo: a request batched before a pause that outlasts the batch is refunded, "+
		"fund works while paused", func(t *testing.T) {
		request := newToTempoRequest(t, ctx, apex, cardanofw.ChainIDVector, user, user, amount)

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

	t.Run("Tempo to Vector: a request the oracles reject is refunded on Tempo after a pause ends", func(t *testing.T) {
		const unregisteredChainID = 99

		// the refund keeps the min fee, so a higher fee shows the currency coming back too
		fee := new(big.Int).Mul(tempoConfig.MinBridgingFee, big.NewInt(2))
		operationFee := tempoConfig.MinOperationFee
		sent := big.NewInt(2_000_000)

		tokensInfo, err := apex.GetBridgingTokensInfo(
			cardanofw.ChainIDTempo, cardanofw.ChainIDVector, cardanofw.TAP3XTokenID)
		require.NoError(t, err)

		before := currencyBalance(t, ctx, tempo, user.TempoAddress)
		tokensBefore := tokenBalance(t, ctx, apex, user, cardanofw.ChainIDTempo, tokensInfo.SrcTokenName)

		// the refund batch is held while the gateway is paused and paid after unpause
		require.NoError(t, apex.StopRelayer())

		txHash, err := tempo.DirectBridgingRequest(user.TempoWallet, unregisteredChainID,
			[]cardanofw.GatewayReceiver{{
				Receiver: user.GetAddress(cardanofw.ChainIDVector),
				Amount:   sent,
				TokenID:  cardanofw.TAP3XTokenID,
			}}, fee, operationFee)
		require.NoError(t, err)

		afterSend := new(big.Int).Sub(before, cardanofw.DfmToWei(new(big.Int).Add(fee, operationFee)))
		require.Equal(t, afterSend, currencyBalance(t, ctx, tempo, user.TempoAddress))
		require.Equal(t, new(big.Int).Sub(tokensBefore, cardanofw.DfmToWei(sent)),
			tokenBalance(t, ctx, apex, user, cardanofw.ChainIDTempo, tokensInfo.SrcTokenName))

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

		// the refund mints the tAP3X back and returns the fee less the min fee, which stays in the bridge
		require.NoError(t, apex.WaitForExactAmount(ctx, user, cardanofw.ChainIDTempo,
			tokensBefore, 100, 3*time.Second, tokensInfo.SrcTokenName))
		require.Equal(t, new(big.Int).Add(afterSend, cardanofw.DfmToWei(tempoConfig.MinBridgingFee)),
			currencyBalance(t, ctx, tempo, user.TempoAddress))
	})
}

// Test_SkylineTempo_RefundAfterFailedRefundBatch checks the AP3X the bridge counts on Prime for a
// Prime to Tempo request whose refund batch failed after the gateway was unpaused. A refund claim
// does not count the request's AP3X on Prime and a failed refund batch does not count it back, so
// the request has to stay a refund: a bridging claim retried after it would deliver tAP3X without
// ever counting the AP3X the bridge keeps.
//
// Environment: docker with the tempo-localnet image, APEX_BRIDGE_BINARY built with Tempo support.
func Test_SkylineTempo_RefundAfterFailedRefundBatch(t *testing.T) {
	const settledRetries = 200 // 10 minutes at 3 s

	ctx, cncl := context.WithCancel(context.Background())
	defer cncl()

	apex := cardanofw.SetupAndRunSkylineBridge(
		t, ctx,
		cardanofw.WithAPIKey("test_api_key"),
		cardanofw.WithTempoConfig(cardanofw.NewTempoChainConfig(true)),
	)

	defer require.True(t, apex.ApexBridgeProcessesRunning())

	tempo, ok := apex.GetChainMust(t, cardanofw.ChainIDTempo).(*cardanofw.TestTempoChain)
	require.True(t, ok)

	user := apex.Users[0]
	amount := cardanofw.DfmToWei(big.NewInt(3_000_000))

	primeQuantity := func(t *testing.T) *big.Int {
		t.Helper()

		quantity, err := apex.GetChainTokenQuantity(cardanofw.ChainIDPrime)
		require.NoError(t, err)

		return quantity
	}

	setPaused := func(t *testing.T, paused bool) {
		t.Helper()

		if paused {
			require.NoError(t, tempo.PauseGateway())
		} else {
			require.NoError(t, tempo.UnpauseGateway())
		}

		requireGatewayPaused(t, tempo, paused)
	}

	// the AP3X the bridge counts on Prime for a delivered and for a refunded request
	var deliveredCredit, refundedCredit *big.Int

	t.Run("Prime to Tempo: a delivered request counts its AP3X on Prime", func(t *testing.T) {
		before := primeQuantity(t)

		request := newToTempoRequest(t, ctx, apex, cardanofw.ChainIDPrime, user, newTempoReceiver(t, ctx, tempo), amount)
		request.submit(t, ctx, apex)
		request.requireDelivered(t, ctx, apex, settledRetries)

		deliveredCredit = new(big.Int).Sub(primeQuantity(t), before)
		require.Positive(t, deliveredCredit.Sign())
	})

	t.Run("Prime to Tempo: a refunded request counts no AP3X on Prime", func(t *testing.T) {
		before := primeQuantity(t)

		setPaused(t, true)
		requireToTempoRefund(t, ctx, apex, cardanofw.ChainIDPrime, user, newTempoReceiver(t, ctx, tempo), amount)
		setPaused(t, false)

		refundedCredit = new(big.Int).Sub(primeQuantity(t), before)
	})

	t.Run("Prime to Tempo: a request whose refund batch failed stays a refund "+
		"after the gateway is unpaused", func(t *testing.T) {
		require.NotNil(t, deliveredCredit)
		require.NotNil(t, refundedCredit)

		before := primeQuantity(t)
		receiver := newTempoReceiver(t, ctx, tempo)

		setPaused(t, true)

		request := newToTempoRequest(t, ctx, apex, cardanofw.ChainIDPrime, user, receiver, amount)

		// the oracles refund the request, and its refund batch is never submitted
		require.NoError(t, apex.StopRelayer())

		request.submit(t, ctx, apex)
		request.requireBatched(t, ctx, apex)

		setPaused(t, false)

		// the refund batch fails once its TTL passes, and the request is batched again
		_, timeout := cardanofw.WaitForBatchState(
			ctx, apex, cardanofw.ChainIDPrime, request.txHash, apex.Config.APIKey, false, true,
			cardanofw.BatchStateIncludedInBatch, cardanofw.BatchStateSubmittedToDestination)
		require.False(t, timeout)

		require.NoError(t, apex.StartRelayer(ctx))

		_, err := cardanofw.WaitForRequestStates(ctx, apex, cardanofw.ChainIDPrime, request.txHash,
			apex.Config.APIKey, []string{cardanofw.BatchStateExecuted}, cardanofw.DefaultRequestStateTimeoutSec)
		require.NoError(t, err)

		credit := new(big.Int).Sub(primeQuantity(t), before)
		delivered := tokenBalance(t, ctx, apex, receiver, cardanofw.ChainIDTempo, request.tokensInfo.DstTokenName).
			Cmp(request.receiverBefore) != 0

		if delivered {
			require.Equal(t, deliveredCredit, credit,
				"the request was delivered, but the bridge did not count its AP3X on Prime")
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

// requireToTempoRefund sends AP3X from srcChain to Tempo and checks that the oracles refund it: the
// sender gets AP3X back on srcChain and the receiver gets no tAP3X on Tempo
func requireToTempoRefund(
	t *testing.T, ctx context.Context, apex *cardanofw.ApexSystem, srcChain cardanofw.ChainID,
	sender, receiver *cardanofw.TestApexUser, amount *big.Int,
) {
	t.Helper()

	request := newToTempoRequest(t, ctx, apex, srcChain, sender, receiver, amount)
	request.submit(t, ctx, apex)
	request.requireRefunded(t, ctx, apex, 100)
}

// toTempoRequest is an AP3X to tAP3X transfer to Tempo with the balances around it. AP3X is the
// source chain's currency, so the fees and the refund fee are paid in it as well.
type toTempoRequest struct {
	srcChain         cardanofw.ChainID
	sender, receiver *cardanofw.TestApexUser
	amount           *big.Int
	tokensInfo       *cardanofw.BridgingTokensInfo
	senderBefore     *big.Int
	senderAfterSend  *big.Int
	receiverBefore   *big.Int
	txHash           string
}

func newToTempoRequest(
	t *testing.T, ctx context.Context, apex *cardanofw.ApexSystem, srcChain cardanofw.ChainID,
	sender, receiver *cardanofw.TestApexUser, amount *big.Int,
) *toTempoRequest {
	t.Helper()

	tokensInfo, err := apex.GetBridgingTokensInfo(srcChain, cardanofw.ChainIDTempo, cardanofw.AP3XTokenID)
	require.NoError(t, err)

	return &toTempoRequest{
		srcChain:       srcChain,
		sender:         sender,
		receiver:       receiver,
		amount:         amount,
		tokensInfo:     tokensInfo,
		senderBefore:   tokenBalance(t, ctx, apex, sender, srcChain, tokensInfo.SrcTokenName),
		receiverBefore: tokenBalance(t, ctx, apex, receiver, cardanofw.ChainIDTempo, tokensInfo.DstTokenName),
	}
}

// send submits the request and returns its error instead of failing the test, so that it can run
// in a goroutine
func (r *toTempoRequest) send(ctx context.Context, apex *cardanofw.ApexSystem) (err error) {
	r.txHash, err = apex.SubmitBridgingRequest(cardanofw.SubmitBridgingRequestData{
		Context:          ctx,
		SourceChain:      r.srcChain,
		DestinationChain: cardanofw.ChainIDTempo,
		Sender:           r.sender,
		WeiAmount:        r.amount,
		SrcTokenID:       cardanofw.AP3XTokenID,
		Receivers:        []*cardanofw.TestApexUser{r.receiver},
		TokensInfo:       r.tokensInfo,
	})

	return err
}

// submit sends the request and waits for the sent AP3X to leave the sender, so that a higher
// balance later is the refund
func (r *toTempoRequest) submit(t *testing.T, ctx context.Context, apex *cardanofw.ApexSystem) {
	t.Helper()

	require.NoError(t, r.send(ctx, apex))
	r.requireSent(t, ctx, apex, 30)
}

func (r *toTempoRequest) requireSent(
	t *testing.T, ctx context.Context, apex *cardanofw.ApexSystem, numRetries int,
) {
	t.Helper()

	fmt.Printf("Tx sent. hash: %s\n", r.txHash)

	// the sender also pays the fees and the transaction fee
	atMost := new(big.Int).Sub(r.senderBefore, r.amount)

	balance, err := apex.WaitForAmount(ctx, r.sender, r.srcChain, func(val *big.Int) bool {
		return val.Cmp(atMost) <= 0
	}, numRetries, 2*time.Second, r.tokensInfo.SrcTokenName)
	require.NoError(t, err)

	r.senderAfterSend = balance
}

// requireBatched waits until the request is in a batch the validators signed
func (r *toTempoRequest) requireBatched(t *testing.T, ctx context.Context, apex *cardanofw.ApexSystem) {
	t.Helper()

	// with the relayer stopped, the validators move a confirmed batch's requests on to
	// SubmittedToDestination, sometimes between two polls of IncludedInBatch
	_, err := cardanofw.WaitForRequestStates(ctx, apex, r.srcChain, r.txHash, apex.Config.APIKey,
		[]string{cardanofw.BatchStateIncludedInBatch, cardanofw.BatchStateSubmittedToDestination},
		cardanofw.DefaultRequestStateTimeoutSec)
	require.NoError(t, err)
}

// requireRefunded waits for the sender to get AP3X back (the amount and fees less the refund fee)
// and checks that the receiver got no tAP3X
func (r *toTempoRequest) requireRefunded(
	t *testing.T, ctx context.Context, apex *cardanofw.ApexSystem, numRetries int,
) {
	t.Helper()

	require.NotNil(t, r.senderAfterSend, "the request was not sent")

	// the refund returns at least the amount
	atLeast := new(big.Int).Add(r.senderAfterSend, r.amount)

	_, err := apex.WaitForAmount(ctx, r.sender, r.srcChain, func(val *big.Int) bool {
		return val.Cmp(atLeast) >= 0
	}, numRetries, 3*time.Second, r.tokensInfo.SrcTokenName)
	require.NoError(t, err)

	require.Equal(t, r.receiverBefore,
		tokenBalance(t, ctx, apex, r.receiver, cardanofw.ChainIDTempo, r.tokensInfo.DstTokenName))
}

func (r *toTempoRequest) requireDelivered(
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

// tempoAddressUser is a Tempo receiver without a key
func tempoAddressUser(addr types.Address) *cardanofw.TestApexUser {
	return &cardanofw.TestApexUser{HasTempoWallet: true, TempoAddress: addr}
}

// copyGatewayCheckout copies a local apex-evm-gateway checkout without its build output and links
// its node_modules, so that the copy compiles without changing the checkout
func copyGatewayCheckout(t *testing.T, src, dst string) {
	t.Helper()

	output, err := exec.Command("rsync", "-a",
		"--exclude", "/node_modules", "--exclude", "/artifacts", "--exclude", "/cache",
		"--exclude", "/typechain-types", "--exclude", "/.git",
		src+"/", dst+"/").CombinedOutput()
	require.NoError(t, err, "rsync failed: %s", output)

	require.NoError(t, os.Symlink(filepath.Join(src, "node_modules"), filepath.Join(dst, "node_modules")))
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

	version, ok := tempoCall(t, tempo, contract, gatewayVersionMethod).(string)
	require.True(t, ok)

	return version
}

// tempoCall calls a view method without arguments and returns its only output
func tempoCall(t *testing.T, tempo *cardanofw.TestTempoChain, contract types.Address, method *abi.Method) any {
	t.Helper()

	rpc, err := tempo.JSONRPC()
	require.NoError(t, err)

	relayer, err := txrelayer.NewTxRelayer(txrelayer.WithClient(rpc))
	require.NoError(t, err)

	input, err := method.Encode([]any{})
	require.NoError(t, err)

	response, err := relayer.Call(types.ZeroAddress, contract, input)
	require.NoError(t, err)

	out, err := hex.DecodeString(strings.TrimPrefix(response, "0x"))
	require.NoError(t, err)

	decoded, err := method.Outputs.Decode(out)
	require.NoError(t, err)

	values, ok := decoded.(map[string]any)
	require.True(t, ok)

	return values["0"]
}
