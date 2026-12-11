package e2e

import (
	"context"
	"math/big"
	"testing"

	"github.com/0xPolygon/polygon-edge/crypto"
	"github.com/0xPolygon/polygon-edge/e2e-polybft/cardanofw"
	"github.com/0xPolygon/polygon-edge/e2e-polybft/e2ehelper"
	"github.com/0xPolygon/polygon-edge/e2e-polybft/tempofw"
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
