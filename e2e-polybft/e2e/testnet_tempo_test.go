package e2e

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"testing"

	"github.com/0xPolygon/polygon-edge/e2e-polybft/cardanofw"
	"github.com/0xPolygon/polygon-edge/e2e-polybft/e2ehelper"
	"github.com/0xPolygon/polygon-edge/e2e-polybft/tempofw"
	"github.com/Ethernal-Tech/cardano-infrastructure/common"
	cardanowallet "github.com/Ethernal-Tech/cardano-infrastructure/wallet"
	"github.com/stretchr/testify/require"
)

// The Tempo testnet tests bridge AP3X on Prime, Vector and Nexus to tAP3X on Moderato and back. They
// use one user of their own, after the users of the Skyline and Solana testnet tests. The Skyline fund
// and defund go over every user, so in the testnet keys this user has the Prime, Vector, Cardano and
// Nexus keys as well as tempoPK. Moderato's faucet funds the user with OUSD for the bridging fees and
// pathUSD for gas; the funder sends it AP3X.

const tempoTestUserIndex = skylineTestsUserCnt + 1

var (
	tempoAP3XChains = []cardanofw.ChainID{cardanofw.ChainIDPrime, cardanofw.ChainIDVector, cardanofw.ChainIDNexus}
	tempoTestChains = append(append([]cardanofw.ChainID{}, tempoAP3XChains...), cardanofw.ChainIDTempo)
)

func setupTempoTestnet(t *testing.T) (*cardanofw.ApexSystem, *cardanofw.TestApexUser) {
	t.Helper()

	apex, err := cardanofw.SetupSkylineRemoteBridge(t, cardanofw.GetTestnetSkylineBridgeConfig())
	require.NoError(t, err)

	require.Greater(t, len(apex.Users), tempoTestUserIndex, "the testnet keys have no Tempo test user")

	user := apex.Users[tempoTestUserIndex]
	require.True(t, user.HasVectorWallet && user.HasCardanoWallet && user.HasNexusWallet && user.HasTempoWallet,
		"the Tempo test user lacks a key in the testnet keys")

	return apex, user
}

func Test_E2E_SkylineTempoTestnetFund(t *testing.T) {
	ctx, cncl := context.WithCancel(context.Background())
	defer cncl()

	apex, user := setupTempoTestnet(t)

	require.NotNil(t, apex.FunderUser)

	// enough for the sequential Vector sends, their fees and the refund scenarios
	tokensToFund := cardanofw.ApexToWei(big.NewInt(40))

	printTempoUserBalances(t, ctx, apex, user)

	require.NoError(t, tempofw.FundAddress(ctx, apex.TempoInfo.JSONRPCAddr, user.TempoAddress))

	ousd, err := apex.GetBalance(ctx, user, cardanofw.ChainIDTempo)
	require.NoError(t, err)
	require.Positive(t, ousd[cardanowallet.AdaTokenName].Sign(), "the faucet gave the Tempo user no OUSD")

	var errs []error

	for _, chain := range tempoAP3XChains {
		// resubmit the transaction in case of error because of a possible rollback
		txHash, err := common.ExecuteWithRetry(ctx, func(ctx context.Context) (string, error) {
			txHash, err := apex.SubmitTx(ctx, chain, apex.FunderUser, user.GetAddress(chain),
				tokensToFund, nil, nil, nil)
			if errors.Is(err, common.ErrRetryTimeout) {
				return "", common.ErrRetryTryAgain
			}

			return txHash, err
		}, common.WithIsRetryableError(cardanofw.IsRetryableSubmitTx))
		if err != nil {
			if isUnknownBlockRPCError(err) {
				fmt.Printf("funding non-fatal error for chain %s, address: %s, txHash: %s: %v\n",
					chain, user.GetAddress(chain), txHash, err)

				continue
			}

			errs = append(errs, fmt.Errorf("error while funding %s addr %s: %w", chain, user.GetAddress(chain), err))

			continue
		}

		fmt.Printf("%s funded, txHash: %s\n", chain, txHash)
	}

	require.NoError(t, errors.Join(errs...))

	printTempoUserBalances(t, ctx, apex, user)
}

func Test_E2E_SkylineTempoTestnetPrintBalances(t *testing.T) {
	ctx, cncl := context.WithCancel(context.Background())
	defer cncl()

	apex, user := setupTempoTestnet(t)

	printTempoUserBalances(t, ctx, apex, user)
}

func Test_E2E_SkylineTempoSanityCheck(t *testing.T) {
	ctx, cncl := context.WithCancel(context.Background())
	defer cncl()

	apex, user := setupTempoTestnet(t)

	sendAmount := big.NewInt(apexSendAmountWei)

	for _, chain := range tempoAP3XChains {
		fmt.Printf("bridging from %s to %s, srcTokenID: %d\n", chain, cardanofw.ChainIDTempo, cardanofw.AP3XTokenID)

		e2ehelper.ExecuteSingleBridging(
			t, ctx, apex, user, user, chain, cardanofw.ChainIDTempo, sendAmount, cardanofw.AP3XTokenID, false,
			bridgingOpts...)

		fmt.Printf("bridging from %s to %s, srcTokenID: %d\n", cardanofw.ChainIDTempo, chain, cardanofw.TAP3XTokenID)

		e2ehelper.ExecuteSingleBridging(
			t, ctx, apex, user, user, cardanofw.ChainIDTempo, chain, sendAmount, cardanofw.TAP3XTokenID, false,
			bridgingOpts...)
	}
}

func TestE2E_SkylineTempoTestnetBridge_ValidScenarios(t *testing.T) {
	ctx, cncl := context.WithCancel(context.Background())
	defer cncl()

	apex, user := setupTempoTestnet(t)

	const numOfInstanceForSequentialTests = 3

	sendAmount := big.NewInt(apexSendAmountWei)

	for _, chain := range tempoAP3XChains {
		t.Run(fmt.Sprintf("%s -> Tempo - AP3X to tAP3X", chain), func(t *testing.T) {
			e2ehelper.ExecuteSingleBridging(
				t, ctx, apex, user, user, chain, cardanofw.ChainIDTempo, sendAmount, cardanofw.AP3XTokenID, false,
				bridgingOpts...)
		})

		t.Run(fmt.Sprintf("Tempo -> %s - tAP3X to AP3X", chain), func(t *testing.T) {
			e2ehelper.ExecuteSingleBridging(
				t, ctx, apex, user, user, cardanofw.ChainIDTempo, chain, sendAmount, cardanofw.TAP3XTokenID, false,
				bridgingOpts...)
		})
	}

	t.Run("Vector -> Tempo sequential", func(t *testing.T) {
		e2ehelper.ExecuteBridgingWaitAfterSubmits(
			t, ctx, apex, numOfInstanceForSequentialTests, user,
			cardanofw.ChainIDVector, cardanofw.ChainIDTempo, sendAmount, cardanofw.AP3XTokenID, bridgingOpts...)
	})

	t.Run("Tempo -> Vector sequential", func(t *testing.T) {
		e2ehelper.ExecuteBridgingWaitAfterSubmits(
			t, ctx, apex, numOfInstanceForSequentialTests, user,
			cardanofw.ChainIDTempo, cardanofw.ChainIDVector, sendAmount, cardanofw.TAP3XTokenID, bridgingOpts...)
	})
}

func TestE2E_SkylineTempoTestnetBridge_InvalidScenarios(t *testing.T) {
	ctx, cncl := context.WithCancel(context.Background())
	defer cncl()

	apex, user := setupTempoTestnet(t)

	// the refund fee is taken from the sent amount
	refundAmount := cardanofw.ApexToWei(big.NewInt(3))

	t.Run("Vector -> Tempo - a protocol address the gateway cannot credit gets a refund", func(t *testing.T) {
		requireTestnetToTempoRefund(
			t, ctx, apex, cardanofw.ChainIDVector, user, tempoAddressUser(tempoFeeManagerAddress), refundAmount)
	})

	t.Run("Prime -> Tempo - a TIP-20 token address the gateway cannot credit gets a refund", func(t *testing.T) {
		requireTestnetToTempoRefund(
			t, ctx, apex, cardanofw.ChainIDPrime, user, tempoAddressUser(apex.TempoInfo.CurrencyTokenAddress),
			refundAmount)
	})
}

// requireTestnetToTempoRefund is requireToTempoRefund with the waits of the testnet: up to 10 minutes
// for the send to land and up to 20 minutes for the refund
func requireTestnetToTempoRefund(
	t *testing.T, ctx context.Context, apex *cardanofw.ApexSystem, srcChain cardanofw.ChainID,
	sender, receiver *cardanofw.TestApexUser, amount *big.Int,
) {
	t.Helper()

	request := newToTempoRequest(t, ctx, apex, srcChain, sender, receiver, amount)
	require.NoError(t, request.send(ctx, apex))
	request.requireSent(t, ctx, apex, 300)
	request.requireRefunded(t, ctx, apex, 400)
}

// printTempoUserBalances prints the AP3X of the user on Prime, Vector and Nexus, and its OUSD and
// tAP3X on Tempo
func printTempoUserBalances(
	t *testing.T, ctx context.Context, apex *cardanofw.ApexSystem, user *cardanofw.TestApexUser,
) {
	t.Helper()

	fmt.Printf("=============================\n")

	for _, chain := range tempoTestChains {
		balances, err := apex.GetBalance(ctx, user, chain)
		if err != nil {
			fmt.Printf("%s addr: %s, balance: %v\n", chain, user.GetAddress(chain), err)

			continue
		}

		fmt.Printf("%s addr: %s\n", chain, user.GetAddress(chain))

		currencyName := "AP3X"
		if chain == cardanofw.ChainIDTempo {
			currencyName = cardanofw.OUSDTokenName
		}

		for name, amount := range balances {
			if name == cardanowallet.AdaTokenName {
				name = currencyName
			}

			fmt.Printf("  %s = %s\n", name, amount)
		}
	}

	tAP3X := apex.TempoInfo.Tokens[cardanofw.TAP3XTokenID].ChainSpecific

	balances, err := apex.GetBalanceWithTokenName(ctx, user, cardanofw.ChainIDTempo, tAP3X)
	if err != nil {
		fmt.Printf("%s %s balance: %v\n", cardanofw.ChainIDTempo, cardanofw.TAP3XTokenName, err)
	} else {
		fmt.Printf("  %s = %s\n", cardanofw.TAP3XTokenName, balances[tAP3X])
	}

	fmt.Printf("=============================\n")
}
