package e2e

import (
	"context"
	"fmt"
	"io"
	"maps"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/0xPolygon/polygon-edge/e2e-polybft/cardanofw"
	"github.com/0xPolygon/polygon-edge/e2e-polybft/e2ehelper"
	cardanowallet "github.com/Ethernal-Tech/cardano-infrastructure/wallet"
	"github.com/Ethernal-Tech/solana-infrastructure/sendtx/skyline_program"
	solanawallet "github.com/Ethernal-Tech/solana-infrastructure/wallet"
	bin "github.com/gagliardetto/binary"
	"github.com/gagliardetto/solana-go"
	"github.com/stretchr/testify/require"
)

// To run solana tests be sure to have necessary tools installed:
// https://solana.com/docs/intro/installation
//
// For v1 solana transactions we need higher version of solana-test-validator
// update with: curl --proto '=https' --tlsv1.2 -sSfL https://solana-install.solana.workers.dev | bash

func Test_SkylineSolana_AllDirections(t *testing.T) {
	const (
		apiKey = "test_api_key"
	)

	ctx, cncl := context.WithCancel(context.Background())
	defer cncl()

	primeConfig, cardanoConfig := cardanofw.NewPrimeChainConfig(), cardanofw.NewCardanoChainConfig(true)
	vectorConfig := cardanofw.NewVectorChainConfig(map[uint16]string{
		cardanofw.ASOLTokenID:  cardanofw.ASOLTokenName,
		cardanofw.USDTTokenID:  cardanofw.USDTTokenName,
		cardanofw.SAP3XTokenID: cardanofw.SAP3XTokenName,
	})
	nexusConfig := cardanofw.NewNexusChainConfig(true)

	solanaConfig := cardanofw.NewSolanaChainConfig(true)

	apex := cardanofw.SetupAndRunSkylineBridge(
		t, ctx,
		cardanofw.WithAPIKey(apiKey),
		cardanofw.WithCardanoConfig(cardanoConfig),
		cardanofw.WithPrimeConfig(primeConfig),
		cardanofw.WithVectorConfig(vectorConfig),
		cardanofw.WithSolanaConfig(solanaConfig),
		cardanofw.WithNexusConfig(nexusConfig),
		cardanofw.WithUserCnt(1),
	)

	defer require.True(t, apex.ApexBridgeProcessesRunning())

	fmt.Println("solana user addr: ", apex.Users[0].SolanaAddress)
	balance, err := apex.GetBalance(ctx, apex.Users[0], cardanofw.ChainIDSolana)
	require.NoError(t, err)
	fmt.Println("solana user SOL balance: ", balance)
	time.Sleep(1 * time.Second)

	balance, err = apex.GetBalanceWithTokenName(ctx, apex.Users[0], cardanofw.ChainIDSolana, cardanofw.WSOLMintAddress)
	require.NoError(t, err)
	fmt.Println("solana user wSOL balance: ", balance)

	t.Run("Min amount bridging tests", func(t *testing.T) {
		e2ehelper.ExecuteSingleBridging(
			t, ctx, apex, apex.Users[0], apex.Users[0], cardanofw.ChainIDSolana, cardanofw.ChainIDVector, cardanofw.LamportToWei(solanaConfig.MinTokenBridgingAmount),
			cardanofw.WSOLTokenID, true)

		e2ehelper.ExecuteSingleBridging(
			t, ctx, apex, apex.Users[0], apex.Users[0], cardanofw.ChainIDVector, cardanofw.ChainIDSolana, cardanofw.LamportToWei(solanaConfig.MinTokenBridgingAmount),
			cardanofw.ASOLTokenID, true)
	})

	t.Run("SOL -> Vector", func(t *testing.T) {
		e2ehelper.ExecuteSingleBridging(
			t, ctx, apex, apex.Users[0], apex.Users[0], cardanofw.ChainIDSolana, cardanofw.ChainIDVector, cardanofw.SolanaToWei(big.NewInt(1)),
			cardanofw.WSOLTokenID, true)
	})
	t.Run("Vector -> SOL", func(t *testing.T) {
		relayerUser := &cardanofw.TestApexUser{
			HasSolanaWallet: true,
			SolanaAddress:   apex.SolanaInfo.RelayerAddress,
		}
		relayerBalance, err := apex.GetBalance(ctx, relayerUser, cardanofw.ChainIDSolana)
		require.NoError(t, err)

		e2ehelper.ExecuteSingleBridging(
			t, ctx, apex, apex.Users[0], apex.Users[0], cardanofw.ChainIDVector, cardanofw.ChainIDSolana, cardanofw.SolanaToWei(big.NewInt(1)),
			cardanofw.ASOLTokenID, true)

		relayerBalanceAfter, err := apex.GetBalance(ctx, relayerUser, cardanofw.ChainIDSolana)
		require.NoError(t, err)

		require.True(t, relayerBalanceAfter["lovelace"].Cmp(relayerBalance["lovelace"]) > 0)
	})

	t.Run("SOL -> Nexus", func(t *testing.T) {
		e2ehelper.ExecuteSingleBridging(
			t, ctx, apex, apex.Users[0], apex.Users[0], cardanofw.ChainIDSolana, cardanofw.ChainIDNexus, cardanofw.SolanaToWei(big.NewInt(1)),
			cardanofw.WSOLTokenID, true)
	})

	t.Run("Nexus -> SOL", func(t *testing.T) {
		e2ehelper.ExecuteSingleBridging(
			t, ctx, apex, apex.Users[0], apex.Users[0], cardanofw.ChainIDNexus, cardanofw.ChainIDSolana, cardanofw.SolanaToWei(big.NewInt(1)),
			cardanofw.ASOLTokenID, true)
	})

	t.Run("Vector AP3X -> Solana sAP3X", func(t *testing.T) {
		e2ehelper.ExecuteSingleBridging(
			t, ctx, apex, apex.Users[0], apex.Users[0], cardanofw.ChainIDVector, cardanofw.ChainIDSolana, cardanofw.ApexToWei(big.NewInt(1)),
			cardanofw.AP3XTokenID, true)
	})

	t.Run("Solana sAP3X -> Vector AP3X", func(t *testing.T) {
		e2ehelper.ExecuteSingleBridging(
			t, ctx, apex, apex.Users[0], apex.Users[0], cardanofw.ChainIDSolana, cardanofw.ChainIDVector, cardanofw.ApexToWei(big.NewInt(1)),
			cardanofw.SAP3XTokenID, true)
	})

	t.Run("Nexus AP3X -> Solana sAP3X", func(t *testing.T) {
		e2ehelper.ExecuteSingleBridging(
			t, ctx, apex, apex.Users[0], apex.Users[0], cardanofw.ChainIDNexus, cardanofw.ChainIDSolana, cardanofw.ApexToWei(big.NewInt(1)),
			cardanofw.AP3XTokenID, true)
	})

	t.Run("Solana sAP3X -> Nexus AP3X", func(t *testing.T) {
		e2ehelper.ExecuteSingleBridging(
			t, ctx, apex, apex.Users[0], apex.Users[0], cardanofw.ChainIDSolana, cardanofw.ChainIDNexus, cardanofw.ApexToWei(big.NewInt(1)),
			cardanofw.SAP3XTokenID, true)
	})

	// mint VS and NS tokens to the user
	_, err = cardanofw.FundUserWithToken(ctx, apex, cardanofw.ChainIDVector,
		apex.VectorInfo.GenesisWallet, apex.Users[0], cardanofw.VSTokenName,
		cardanofw.ApexToWei(big.NewInt(400_000_000)), cardanofw.ApexToWei(big.NewInt(1)), cardanofw.ApexToWei(big.NewInt(400_000_000)))
	require.NoError(t, err)

	nexusChain := apex.GetChainMust(t, cardanofw.ChainIDNexus).(*cardanofw.TestEVMChain)
	err = nexusChain.FundUsersWithToken(apex.Users[0].GetAddress(cardanofw.ChainIDNexus), cardanofw.DfmToWei(big.NewInt(400_000_000)), cardanofw.NSTokenID)
	require.NoError(t, err)

	userBalance, err := apex.GetBalanceWithTokenName(ctx, apex.Users[0], cardanofw.ChainIDVector, apex.VectorInfo.Tokens[cardanofw.VSTokenID].ChainSpecific)
	require.NoError(t, err)
	fmt.Println("vector user VS balance: ", userBalance)
	userBalance, err = apex.GetBalanceWithTokenName(ctx, apex.Users[0], cardanofw.ChainIDNexus, apex.NexusInfo.Tokens[cardanofw.NSTokenID].ChainSpecific)
	require.NoError(t, err)
	fmt.Println("nexus user NS balance: ", userBalance)

	t.Run("Vector VS -> Solana VS", func(t *testing.T) {
		e2ehelper.ExecuteSingleBridging(
			t, ctx, apex, apex.Users[0], apex.Users[0], cardanofw.ChainIDVector, cardanofw.ChainIDSolana, cardanofw.ApexToWei(big.NewInt(1)),
			cardanofw.VSTokenID, true)
	})

	t.Run("Solana VS -> Vector VS", func(t *testing.T) {
		e2ehelper.ExecuteSingleBridging(
			t, ctx, apex, apex.Users[0], apex.Users[0], cardanofw.ChainIDSolana, cardanofw.ChainIDVector, cardanofw.ApexToWei(big.NewInt(1)),
			cardanofw.VSTokenID, true)
	})

	t.Run("Nexus NS -> Solana NS", func(t *testing.T) {
		e2ehelper.ExecuteSingleBridging(
			t, ctx, apex, apex.Users[0], apex.Users[0], cardanofw.ChainIDNexus, cardanofw.ChainIDSolana, cardanofw.ApexToWei(big.NewInt(1)),
			cardanofw.NSTokenID, true)
	})

	t.Run("Solana NS -> Nexus NS", func(t *testing.T) {
		e2ehelper.ExecuteSingleBridging(
			t, ctx, apex, apex.Users[0], apex.Users[0], cardanofw.ChainIDSolana, cardanofw.ChainIDNexus, cardanofw.ApexToWei(big.NewInt(1)),
			cardanofw.NSTokenID, true)
	})
}

func Test_SkylineSolana_ForceFullBatch(t *testing.T) {
	const (
		apiKey = "test_api_key"
	)

	ctx, cncl := context.WithCancel(context.Background())
	defer cncl()

	primeConfig, cardanoConfig := cardanofw.NewPrimeChainConfig(), cardanofw.NewCardanoChainConfig(true)
	vectorConfig := cardanofw.NewVectorChainConfig(map[uint16]string{
		cardanofw.ASOLTokenID:  cardanofw.ASOLTokenName,
		cardanofw.USDTTokenID:  cardanofw.USDTTokenName,
		cardanofw.SAP3XTokenID: cardanofw.SAP3XTokenName,
	})
	nexusConfig := cardanofw.NewNexusChainConfig(true)

	solanaConfig := cardanofw.NewSolanaChainConfig(true)

	apex := cardanofw.SetupAndRunSkylineBridge(
		t, ctx,
		cardanofw.WithAPIKey(apiKey),
		cardanofw.WithCardanoConfig(cardanoConfig),
		cardanofw.WithPrimeConfig(primeConfig),
		cardanofw.WithVectorConfig(vectorConfig),
		cardanofw.WithSolanaConfig(solanaConfig),
		cardanofw.WithNexusConfig(nexusConfig),
		cardanofw.WithUserCnt(2),
	)

	defer require.True(t, apex.ApexBridgeProcessesRunning())

	t.Run("SOL -> Vector", func(t *testing.T) {
		e2ehelper.ExecuteSingleBridging(
			t, ctx, apex, apex.Users[0], apex.Users[0], cardanofw.ChainIDSolana, cardanofw.ChainIDVector, cardanofw.SolanaToWei(big.NewInt(5)),
			cardanofw.WSOLTokenID, true)
	})

	// mint VS and NS tokens to the user
	_, err := cardanofw.FundUserWithToken(ctx, apex, cardanofw.ChainIDVector,
		apex.VectorInfo.GenesisWallet, apex.Users[0], cardanofw.VSTokenName,
		cardanofw.ApexToWei(big.NewInt(500_000_000)), cardanofw.ApexToWei(big.NewInt(1)), cardanofw.ApexToWei(big.NewInt(500_000_000)))
	require.NoError(t, err)

	_, err = cardanofw.FundUserWithToken(ctx, apex, cardanofw.ChainIDVector,
		apex.VectorInfo.GenesisWallet, apex.Users[0], cardanofw.VS1TokenName,
		cardanofw.ApexToWei(big.NewInt(500_000_000)), cardanofw.ApexToWei(big.NewInt(1)), cardanofw.ApexToWei(big.NewInt(500_000_000)))
	require.NoError(t, err)

	nexusChain := apex.GetChainMust(t, cardanofw.ChainIDNexus).(*cardanofw.TestEVMChain)
	err = nexusChain.FundUsersWithToken(apex.Users[0].GetAddress(cardanofw.ChainIDNexus), cardanofw.DfmToWei(big.NewInt(500_000_000)), cardanofw.NSTokenID)
	require.NoError(t, err)

	userBalance, err := apex.GetBalanceWithTokenName(ctx, apex.Users[0], cardanofw.ChainIDVector, apex.VectorInfo.Tokens[cardanofw.VSTokenID].ChainSpecific)
	require.NoError(t, err)
	fmt.Println("vector user VS balance: ", userBalance)
	userBalance, err = apex.GetBalanceWithTokenName(ctx, apex.Users[0], cardanofw.ChainIDNexus, apex.NexusInfo.Tokens[cardanofw.NSTokenID].ChainSpecific)
	require.NoError(t, err)
	fmt.Println("nexus user NS balance: ", userBalance)

	bridgingsCount := 5

	solanaReceivers := make([]*cardanofw.TestApexUser, 3*bridgingsCount)
	for i := range len(solanaReceivers) {
		solanaReceivers[i], err = cardanofw.NewTestApexUser(cardanofw.NewApexNetworkTypes(cardanofw.ApexNetworkTypesParams{
			PrimeConfig:   primeConfig,
			VectorConfig:  vectorConfig,
			CardanoConfig: cardanoConfig,
			NexusConfig:   nexusConfig,
			SolanaConfig:  solanaConfig,
		}))
		require.NoError(t, err)
	}

	relayerUser := &cardanofw.TestApexUser{
		HasSolanaWallet: true,
		SolanaAddress:   apex.SolanaInfo.RelayerAddress,
	}

	for i := range 3 {
		t.Run("TEST SOLANA BRIDGING", func(t *testing.T) {
			wg := sync.WaitGroup{}

			wg.Add(bridgingsCount)

			relayerBalance, err := apex.GetBalance(ctx, relayerUser, cardanofw.ChainIDSolana)
			require.NoError(t, err)

			offset := i * bridgingsCount

			go func() {
				defer wg.Done()
				e2ehelper.ExecuteSingleBridging(
					t, ctx, apex, apex.Users[0], solanaReceivers[offset+0], cardanofw.ChainIDVector, cardanofw.ChainIDSolana, cardanofw.ApexToWei(big.NewInt(1)),
					cardanofw.VSTokenID, false, e2ehelper.WithTimeoutConfig(
						e2ehelper.NewTimeoutConfig(
							e2ehelper.WithBridgingRetryWaitTime(10*time.Second),
							e2ehelper.WithBridgingNumRetries(150),
						)),
				)
			}()

			go func() {
				defer wg.Done()
				e2ehelper.ExecuteSingleBridging(
					t, ctx, apex, apex.Users[0], solanaReceivers[offset+1], cardanofw.ChainIDVector, cardanofw.ChainIDSolana, cardanofw.ApexToWei(big.NewInt(1)),
					cardanofw.VS1TokenID, false, e2ehelper.WithTimeoutConfig(
						e2ehelper.NewTimeoutConfig(
							e2ehelper.WithBridgingRetryWaitTime(10*time.Second),
							e2ehelper.WithBridgingNumRetries(150),
						)),
				)
			}()

			go func() {
				defer wg.Done()
				e2ehelper.ExecuteSingleBridging(
					t, ctx, apex, apex.Users[1], solanaReceivers[offset+2], cardanofw.ChainIDVector, cardanofw.ChainIDSolana, cardanofw.ApexToWei(big.NewInt(1)),
					cardanofw.AP3XTokenID, false, e2ehelper.WithTimeoutConfig(
						e2ehelper.NewTimeoutConfig(
							e2ehelper.WithBridgingRetryWaitTime(10*time.Second),
							e2ehelper.WithBridgingNumRetries(150),
						)),
				)
			}()

			go func() {
				defer wg.Done()
				e2ehelper.ExecuteSingleBridging(
					t, ctx, apex, apex.Users[0], solanaReceivers[offset+3], cardanofw.ChainIDNexus, cardanofw.ChainIDSolana, cardanofw.ApexToWei(big.NewInt(1)),
					cardanofw.NSTokenID, false, e2ehelper.WithTimeoutConfig(
						e2ehelper.NewTimeoutConfig(
							e2ehelper.WithBridgingRetryWaitTime(10*time.Second),
							e2ehelper.WithBridgingNumRetries(150),
						)),
				)
			}()

			go func() {
				defer wg.Done()
				e2ehelper.ExecuteSingleBridging(
					t, ctx, apex, apex.Users[0], solanaReceivers[offset+4], cardanofw.ChainIDVector, cardanofw.ChainIDSolana, cardanofw.SolanaToWei(big.NewInt(1)),
					cardanofw.ASOLTokenID, false, e2ehelper.WithTimeoutConfig(
						e2ehelper.NewTimeoutConfig(
							e2ehelper.WithBridgingRetryWaitTime(10*time.Second),
							e2ehelper.WithBridgingNumRetries(150),
						)),
				)
			}()

			wg.Wait()

			relayerBalanceAfter, err := apex.GetBalance(ctx, relayerUser, cardanofw.ChainIDSolana)
			require.NoError(t, err)

			diff := new(big.Int).Sub(relayerBalanceAfter["lovelace"], relayerBalance["lovelace"])
			fee := new(big.Int).Sub(cardanofw.LamportToWei(big.NewInt(6_000_000*int64(bridgingsCount))), diff)
			fmt.Println("diff: ", cardanofw.WeiToLamport(diff))
			fmt.Println("fee: ", cardanofw.WeiToLamport(fee))
		})
	}
}

func Test_SkylineSolana_OpFeeNotSet(t *testing.T) {
	const (
		apiKey = "test_api_key"
	)

	ctx, cncl := context.WithCancel(context.Background())
	defer cncl()

	primeConfig, cardanoConfig := cardanofw.NewPrimeChainConfig(), cardanofw.NewCardanoChainConfig(true)
	vectorConfig := cardanofw.NewVectorChainConfig(map[uint16]string{
		cardanofw.ASOLTokenID:  cardanofw.ASOLTokenName,
		cardanofw.USDTTokenID:  cardanofw.USDTTokenName,
		cardanofw.SAP3XTokenID: cardanofw.SAP3XTokenName,
	})
	nexusConfig := cardanofw.NewNexusChainConfig(true)

	solanaConfig := cardanofw.NewSolanaChainConfig(true)
	solanaConfig.MinOperationFee = big.NewInt(0)

	apex := cardanofw.SetupAndRunSkylineBridge(
		t, ctx,
		cardanofw.WithAPIKey(apiKey),
		cardanofw.WithCardanoConfig(cardanoConfig),
		cardanofw.WithPrimeConfig(primeConfig),
		cardanofw.WithVectorConfig(vectorConfig),
		cardanofw.WithSolanaConfig(solanaConfig),
		cardanofw.WithNexusConfig(nexusConfig),
		cardanofw.WithUserCnt(1),
	)

	defer require.True(t, apex.ApexBridgeProcessesRunning())

	t.Run("SOL -> Vector", func(t *testing.T) {
		e2ehelper.ExecuteSingleBridging(
			t, ctx, apex, apex.Users[0], apex.Users[0], cardanofw.ChainIDSolana, cardanofw.ChainIDVector, cardanofw.SolanaToWei(big.NewInt(1)),
			cardanofw.WSOLTokenID, false)
	})

	t.Run("SOL -> Nexus", func(t *testing.T) {
		e2ehelper.ExecuteSingleBridging(
			t, ctx, apex, apex.Users[0], apex.Users[0], cardanofw.ChainIDSolana, cardanofw.ChainIDNexus, cardanofw.SolanaToWei(big.NewInt(1)),
			cardanofw.WSOLTokenID, false)
	})
}

func Test_SkylineSolana_UpgradeAndUpdates(t *testing.T) {
	if cardanofw.ShouldSkipE2RRedundantTests() {
		t.Skip()
	}

	const (
		apiKey = "test_api_key"
	)

	ctx, cncl := context.WithCancel(context.Background())
	defer cncl()

	primeConfig, cardanoConfig := cardanofw.NewPrimeChainConfig(), cardanofw.NewCardanoChainConfig(true)
	vectorConfig := cardanofw.NewVectorChainConfig(map[uint16]string{
		cardanofw.ASOLTokenID:  cardanofw.ASOLTokenName,
		cardanofw.USDTTokenID:  cardanofw.USDTTokenName,
		cardanofw.SAP3XTokenID: cardanofw.SAP3XTokenName,
	})
	nexusConfig := cardanofw.NewNexusChainConfig(true)

	solanaConfig := cardanofw.NewSolanaChainConfig(true)
	solanaConfig.DeployLatestProgram = false

	apex := cardanofw.SetupAndRunSkylineBridge(
		t, ctx,
		cardanofw.WithAPIKey(apiKey),
		cardanofw.WithCardanoConfig(cardanoConfig),
		cardanofw.WithPrimeConfig(primeConfig),
		cardanofw.WithVectorConfig(vectorConfig),
		cardanofw.WithSolanaConfig(solanaConfig),
		cardanofw.WithNexusConfig(nexusConfig),
		cardanofw.WithUserCnt(1),
	)

	defer require.True(t, apex.ApexBridgeProcessesRunning())

	nexusChain := apex.GetChainMust(t, cardanofw.ChainIDNexus).(*cardanofw.TestEVMChain)
	err := nexusChain.FundUsersWithToken(apex.Users[0].GetAddress(cardanofw.ChainIDNexus), cardanofw.DfmToWei(big.NewInt(400_000_000)), cardanofw.NSTokenID)
	require.NoError(t, err)

	// Notice: This test is meant to test the upgrade and backward compatibility of the Solana program
	// which can be imposible if there is some breaking changes because of the apex-bridge binary
	// If there was a breaking change set prev program to be similar to the latest one
	// This will fail if the version isn't the latest one
	solanaChain := apex.GetChainMust(t, cardanofw.ChainIDSolana).(*cardanofw.TestSolanaChain)
	version, err := solanaChain.GetProgramVersion(ctx)
	require.NoError(t, err)
	require.Equal(t, "1.1.0", version)

	testFunc := func() {
		t.Run("Bridging after changes", func(t *testing.T) {
			t.Run("SOL -> Vector", func(t *testing.T) {
				e2ehelper.ExecuteSingleBridging(
					t, ctx, apex, apex.Users[0], apex.Users[0], cardanofw.ChainIDSolana, cardanofw.ChainIDVector, cardanofw.SolanaToWei(big.NewInt(1)),
					cardanofw.WSOLTokenID, true)
			})

			t.Run("Vector -> SOL", func(t *testing.T) {
				e2ehelper.ExecuteSingleBridging(
					t, ctx, apex, apex.Users[0], apex.Users[0], cardanofw.ChainIDVector, cardanofw.ChainIDSolana, cardanofw.SolanaToWei(big.NewInt(1)),
					cardanofw.ASOLTokenID, true)
			})

			t.Run("Nexus NS -> Solana NS", func(t *testing.T) {
				e2ehelper.ExecuteSingleBridging(
					t, ctx, apex, apex.Users[0], apex.Users[0], cardanofw.ChainIDNexus, cardanofw.ChainIDSolana, cardanofw.ApexToWei(big.NewInt(1)),
					cardanofw.NSTokenID, true)
			})

			t.Run("Solana NS -> Nexus NS", func(t *testing.T) {
				e2ehelper.ExecuteSingleBridging(
					t, ctx, apex, apex.Users[0], apex.Users[0], cardanofw.ChainIDSolana, cardanofw.ChainIDNexus, cardanofw.ApexToWei(big.NewInt(1)),
					cardanofw.NSTokenID, true)
			})
		})
	}

	testFunc()

	t.Run("Update min bridging amount", func(t *testing.T) {
		minTokenBridgingAmount := solanaConfig.MinTokenBridgingAmount
		newMinTokenBridgingAmount := big.NewInt(2000)

		e2ehelper.ExecuteSingleBridging(
			t, ctx, apex, apex.Users[0], apex.Users[0], cardanofw.ChainIDSolana, cardanofw.ChainIDVector,
			cardanofw.LamportToWei(minTokenBridgingAmount),
			cardanofw.WSOLTokenID, true)

		solanaChain := apex.GetChainMust(t, cardanofw.ChainIDSolana).(*cardanofw.TestSolanaChain)
		err := solanaChain.UpdateMinBridgingAmount(ctx, cardanofw.WSOLTokenID, newMinTokenBridgingAmount)
		require.NoError(t, err)

		_, err = solanaChain.BridgingRequest(cardanofw.BridgingRequestParams{
			Ctx:            ctx,
			DestChainID:    cardanofw.ChainIDVector,
			PrivateKey:     apex.Users[0].SolanaWallet.PrivateKey.String(),
			ChainIDsConfig: "",
			Receivers: map[string]cardanofw.ReceiverAmount{
				apex.Users[0].GetAddress(cardanofw.ChainIDVector): {
					TokenID: cardanofw.WSOLTokenID,
					Amount:  cardanofw.LamportToWei(minTokenBridgingAmount),
				},
			},
			FeeAmount:      solanaConfig.MinBridgingFee,
			OperationFee:   solanaConfig.MinOperationFee,
			IsCurrencySrc:  false,
			IsCurrencyDest: false,
		})
		require.Error(t, err)
		require.ErrorContains(t, err, "BridgingAmountTooLow")

		e2ehelper.ExecuteSingleBridging(
			t, ctx, apex, apex.Users[0], apex.Users[0], cardanofw.ChainIDSolana, cardanofw.ChainIDVector,
			cardanofw.LamportToWei(newMinTokenBridgingAmount),
			cardanofw.WSOLTokenID, true)
	})

	upgraded := t.Run("Upgrade program", func(t *testing.T) {
		solanaChain := apex.GetChainMust(t, cardanofw.ChainIDSolana).(*cardanofw.TestSolanaChain)
		err := solanaChain.UpgradeProgram(ctx)
		require.NoError(t, err)

		version, err := solanaChain.GetProgramVersion(ctx)
		require.NoError(t, err)
		// Make sure to update the version in the test if the program is upgraded
		require.Equal(t, cardanofw.SolanaProgramUpgradeVersion, version)
	})

	testFunc()

	newOpFee := big.NewInt(0).Add(big.NewInt(50000000), solanaConfig.MinOperationFee)

	t.Run("Update fee config - min operation fee", func(t *testing.T) {
		solanaChain := apex.GetChainMust(t, cardanofw.ChainIDSolana).(*cardanofw.TestSolanaChain)
		err := solanaChain.UpdateFeeConfig(ctx, cardanofw.UpdateFeeConfigDto{
			MinOperationFee: newOpFee,
			BridgeFee:       solanaConfig.MinBridgingFee,
		})
		require.NoError(t, err)

		treasuryUser := &cardanofw.TestApexUser{
			HasSolanaWallet: true,
			SolanaAddress:   solanaChain.GetTreasuryAddress(),
		}
		treasuryBalance, err := apex.GetBalance(ctx, treasuryUser, cardanofw.ChainIDSolana)
		require.NoError(t, err)

		e2ehelper.ExecuteSingleBridging(
			t, ctx, apex, apex.Users[0], apex.Users[0], cardanofw.ChainIDSolana, cardanofw.ChainIDVector, cardanofw.SolanaToWei(big.NewInt(1)),
			cardanofw.WSOLTokenID, true)

		treasuryBalanceAfter, err := apex.GetBalance(ctx, treasuryUser, cardanofw.ChainIDSolana)
		require.NoError(t, err)

		diff := new(big.Int).Sub(treasuryBalanceAfter["lovelace"], treasuryBalance["lovelace"])
		require.True(t, diff.Cmp(cardanofw.LamportToWei(newOpFee)) == 0)
	})

	newBridgeFee := big.NewInt(0).Add(big.NewInt(50000000), solanaConfig.MinBridgingFee)

	t.Run("Update fee config - update bridging fee", func(t *testing.T) {
		solanaChain := apex.GetChainMust(t, cardanofw.ChainIDSolana).(*cardanofw.TestSolanaChain)
		err := solanaChain.UpdateFeeConfig(ctx, cardanofw.UpdateFeeConfigDto{
			BridgeFee:       newBridgeFee,
			MinOperationFee: newOpFee,
		})
		require.NoError(t, err)

		relayerUser := &cardanofw.TestApexUser{
			HasSolanaWallet: true,
			SolanaAddress:   apex.SolanaInfo.RelayerAddress,
		}
		relayerBalance, err := apex.GetBalance(ctx, relayerUser, cardanofw.ChainIDSolana)
		require.NoError(t, err)

		e2ehelper.ExecuteSingleBridging(
			t, ctx, apex, apex.Users[0], apex.Users[0], cardanofw.ChainIDSolana, cardanofw.ChainIDVector, cardanofw.SolanaToWei(big.NewInt(1)),
			cardanofw.WSOLTokenID, true)

		e2ehelper.ExecuteSingleBridging(
			t, ctx, apex, apex.Users[0], apex.Users[0], cardanofw.ChainIDVector, cardanofw.ChainIDSolana, cardanofw.SolanaToWei(big.NewInt(1)),
			cardanofw.ASOLTokenID, true)

		relayerBalanceAfter, err := apex.GetBalance(ctx, relayerUser, cardanofw.ChainIDSolana)
		require.NoError(t, err)

		diff := new(big.Int).Sub(relayerBalanceAfter["lovelace"], relayerBalance["lovelace"])
		require.True(t, diff.Cmp(cardanofw.LamportToWei(solanaConfig.MinBridgingFee)) == -1)
	})

	t.Run("Update fee config - update treasury address", func(t *testing.T) {
		newTreasuryWallet, err := solanawallet.NewWallet()
		require.NoError(t, err)

		solanaChain := apex.GetChainMust(t, cardanofw.ChainIDSolana).(*cardanofw.TestSolanaChain)
		err = solanaChain.UpdateFeeConfig(ctx, cardanofw.UpdateFeeConfigDto{
			MinOperationFee: newOpFee,
			BridgeFee:       newBridgeFee,
			UpdateTreasury:  true,
			TreasuryAddress: newTreasuryWallet.PublicKey.String(),
		})
		require.NoError(t, err)

		treasuryUser := &cardanofw.TestApexUser{
			HasSolanaWallet: true,
			SolanaAddress:   newTreasuryWallet.PublicKey.String(),
		}
		treasuryBalance, err := apex.GetBalance(ctx, treasuryUser, cardanofw.ChainIDSolana)
		require.NoError(t, err)

		require.True(t, treasuryBalance["lovelace"].Cmp(big.NewInt(0)) == 0)

		e2ehelper.ExecuteSingleBridging(
			t, ctx, apex, apex.Users[0], apex.Users[0], cardanofw.ChainIDSolana, cardanofw.ChainIDVector, cardanofw.SolanaToWei(big.NewInt(1)),
			cardanofw.WSOLTokenID, true)

		treasuryBalanceAfter, err := apex.GetBalance(ctx, treasuryUser, cardanofw.ChainIDSolana)
		require.NoError(t, err)
		require.True(t, treasuryBalanceAfter["lovelace"].Cmp(cardanofw.LamportToWei(newOpFee)) == 0)
	})

	// Bridge admin (set_authority: FeeConfig and ProgramConfig authority) and program upgrade
	// authority (BPF loader) are separate roles; both start as the deployer's admin key.
	// set_authority exists only in the upgraded program, so every check below needs the upgrade.
	require.True(t, upgraded, "Upgrade program failed; the authority subtests need the upgraded program")

	solanaKeyFundAmount := big.NewInt(50_000_000_000) // 50 SOL, enough for a program upgrade

	newFundedWallet := func(t *testing.T) *solanawallet.Wallet {
		t.Helper()

		wallet, err := solanawallet.NewWallet()
		require.NoError(t, err)
		require.NoError(t, solanaChain.FundAddress(ctx, wallet.PublicKey.String(), solanaKeyFundAmount))

		return wallet
	}

	requireAdmin := func(t *testing.T, want solana.PublicKey) {
		t.Helper()

		programConfigAuthority, feeConfigAuthority, err := solanaChain.GetAuthorities(ctx)
		require.NoError(t, err)
		require.Equal(t, want, programConfigAuthority)
		require.Equal(t, want, feeConfigAuthority)
	}

	requireUpgradeAuthority := func(t *testing.T, want solana.PublicKey) {
		t.Helper()

		upgradeAuthority, err := solanaChain.GetUpgradeAuthority(ctx)
		require.NoError(t, err)
		require.Equal(t, want, upgradeAuthority)
	}

	oldAdmin := solanaChain.GetAdminWallet()
	newAdmin := newFundedWallet(t)

	requireAdmin(t, oldAdmin.PublicKey)
	requireUpgradeAuthority(t, solanaChain.GetUpgradeAuthorityWallet().PublicKey)

	t.Run("Set authority - invalid", func(t *testing.T) {
		t.Run("signer is not the admin", func(t *testing.T) {
			err := solanaChain.SendSetAuthorityTx(ctx, cardanofw.SetAuthorityTxParams{
				Authority:          newFundedWallet(t),
				NewAuthority:       newAdmin.PublicKey,
				NewAuthoritySigner: newAdmin,
			})
			require.ErrorContains(t, err, "Unauthorized")
			requireAdmin(t, oldAdmin.PublicKey)
		})

		t.Run("new authority does not co-sign", func(t *testing.T) {
			err := solanaChain.SendSetAuthorityTx(ctx, cardanofw.SetAuthorityTxParams{
				Authority:                 oldAdmin,
				NewAuthority:              newAdmin.PublicKey,
				NewAuthoritySigner:        newAdmin,
				SkipNewAuthoritySignature: true,
			})
			require.ErrorContains(t, err, "AccountNotSigner")
			requireAdmin(t, oldAdmin.PublicKey)
		})

		t.Run("co-signer differs from the new authority", func(t *testing.T) {
			otherWallet, err := solanawallet.NewWallet()
			require.NoError(t, err)

			err = solanaChain.SendSetAuthorityTx(ctx, cardanofw.SetAuthorityTxParams{
				Authority:          oldAdmin,
				NewAuthority:       newAdmin.PublicKey,
				NewAuthoritySigner: otherWallet,
			})
			require.ErrorContains(t, err, "InvalidNewAuthority")
			requireAdmin(t, oldAdmin.PublicKey)
		})

		t.Run("new authority is the current admin", func(t *testing.T) {
			err := solanaChain.SendSetAuthorityTx(ctx, cardanofw.SetAuthorityTxParams{
				Authority:          oldAdmin,
				NewAuthority:       oldAdmin.PublicKey,
				NewAuthoritySigner: oldAdmin,
			})
			require.ErrorContains(t, err, "InvalidNewAuthority")
			requireAdmin(t, oldAdmin.PublicKey)
		})

		t.Run("new authority is the default key", func(t *testing.T) {
			err := solanaChain.SendSetAuthorityTx(ctx, cardanofw.SetAuthorityTxParams{
				Authority:          oldAdmin,
				NewAuthority:       solana.PublicKey{},
				NewAuthoritySigner: newAdmin,
			})
			require.ErrorContains(t, err, "InvalidNewAuthority")
			requireAdmin(t, oldAdmin.PublicKey)
		})

		t.Run("CLI with a non-admin key", func(t *testing.T) {
			err := solanaChain.SetAuthority(ctx, newFundedWallet(t), newAdmin)
			require.ErrorContains(t, err, "does not match program config authority")
			requireAdmin(t, oldAdmin.PublicKey)
			require.Equal(t, oldAdmin.PublicKey, solanaChain.GetAdminWallet().PublicKey)
		})
	})

	// the subtests below assume newAdmin holds the role
	require.True(t, t.Run("Set authority - rotate admin", func(t *testing.T) {
		require.NoError(t, solanaChain.SetAuthority(ctx, oldAdmin, newAdmin))
		requireAdmin(t, newAdmin.PublicKey)
		// the program upgrade authority does not follow the bridge admin
		requireUpgradeAuthority(t, oldAdmin.PublicKey)
	}), "Set authority - rotate admin failed")

	t.Run("Set authority - previous admin is rejected", func(t *testing.T) {
		err := solanaChain.UpdateFeeConfigWithAdmin(ctx, oldAdmin, cardanofw.UpdateFeeConfigDto{
			MinOperationFee: newOpFee,
			BridgeFee:       newBridgeFee,
		})
		require.ErrorContains(t, err, "Unauthorized")

		err = solanaChain.UpdateMinBridgingAmountWithAdmin(ctx, oldAdmin, cardanofw.WSOLTokenID, big.NewInt(3000))
		require.ErrorContains(t, err, "Unauthorized")

		err = solanaChain.UpgradeProgramWithKeys(ctx, oldAdmin, oldAdmin)
		require.ErrorContains(t, err, "does not match program config authority")

		// the previous admin cannot take the role back
		err = solanaChain.SendSetAuthorityTx(ctx, cardanofw.SetAuthorityTxParams{
			Authority:          oldAdmin,
			NewAuthority:       oldAdmin.PublicKey,
			NewAuthoritySigner: oldAdmin,
		})
		require.ErrorContains(t, err, "Unauthorized")

		requireAdmin(t, newAdmin.PublicKey)
	})

	t.Run("Set authority - new admin manages the bridge", func(t *testing.T) {
		// sign with newAdmin explicitly, not the chain's tracked admin key, so this cannot pass
		// with the old admin if the rotation did not happen
		requireAdmin(t, newAdmin.PublicKey)

		newMinTokenBridgingAmount := big.NewInt(3000)

		require.NoError(t, solanaChain.UpdateMinBridgingAmountWithAdmin(
			ctx, newAdmin, cardanofw.WSOLTokenID, newMinTokenBridgingAmount))

		_, err := solanaChain.BridgingRequest(cardanofw.BridgingRequestParams{
			Ctx:         ctx,
			DestChainID: cardanofw.ChainIDVector,
			PrivateKey:  apex.Users[0].SolanaWallet.PrivateKey.String(),
			Receivers: map[string]cardanofw.ReceiverAmount{
				apex.Users[0].GetAddress(cardanofw.ChainIDVector): {
					TokenID: cardanofw.WSOLTokenID,
					Amount:  cardanofw.LamportToWei(big.NewInt(2000)),
				},
			},
			FeeAmount:    newBridgeFee,
			OperationFee: newOpFee,
		})
		require.ErrorContains(t, err, "BridgingAmountTooLow")

		e2ehelper.ExecuteSingleBridging(
			t, ctx, apex, apex.Users[0], apex.Users[0], cardanofw.ChainIDSolana, cardanofw.ChainIDVector,
			cardanofw.LamportToWei(newMinTokenBridgingAmount),
			cardanofw.WSOLTokenID, true)

		adminOpFee := new(big.Int).Add(newOpFee, big.NewInt(10_000_000))

		require.NoError(t, solanaChain.UpdateFeeConfigWithAdmin(ctx, newAdmin, cardanofw.UpdateFeeConfigDto{
			MinOperationFee: adminOpFee,
			BridgeFee:       newBridgeFee,
		}))

		treasuryUser := &cardanofw.TestApexUser{
			HasSolanaWallet: true,
			SolanaAddress:   solanaChain.GetTreasuryAddress(),
		}
		treasuryBalance, err := apex.GetBalance(ctx, treasuryUser, cardanofw.ChainIDSolana)
		require.NoError(t, err)

		e2ehelper.ExecuteSingleBridging(
			t, ctx, apex, apex.Users[0], apex.Users[0], cardanofw.ChainIDSolana, cardanofw.ChainIDVector,
			cardanofw.SolanaToWei(big.NewInt(1)), cardanofw.WSOLTokenID, true)

		treasuryBalanceAfter, err := apex.GetBalance(ctx, treasuryUser, cardanofw.ChainIDSolana)
		require.NoError(t, err)

		diff := new(big.Int).Sub(treasuryBalanceAfter["lovelace"], treasuryBalance["lovelace"])
		require.Zero(t, diff.Cmp(cardanofw.LamportToWei(adminOpFee)))
	})

	t.Run("Set authority - new admin upgrades with the unchanged upgrade authority", func(t *testing.T) {
		require.NoError(t, solanaChain.UpgradeProgramWithKeys(ctx, newAdmin, oldAdmin))

		version, err := solanaChain.GetProgramVersion(ctx)
		require.NoError(t, err)
		require.Equal(t, cardanofw.SolanaProgramUpgradeVersion, version)
		requireAdmin(t, newAdmin.PublicKey)
	})

	newUpgradeAuthority := newFundedWallet(t)

	t.Run("Set upgrade authority - invalid", func(t *testing.T) {
		t.Run("signer is not the upgrade authority", func(t *testing.T) {
			err := solanaChain.SetUpgradeAuthority(ctx, newFundedWallet(t), newUpgradeAuthority)
			require.Error(t, err)
			requireUpgradeAuthority(t, oldAdmin.PublicKey)
		})

		t.Run("bridge admin is not the upgrade authority", func(t *testing.T) {
			err := solanaChain.SetUpgradeAuthority(ctx, newAdmin, newUpgradeAuthority)
			require.Error(t, err)
			requireUpgradeAuthority(t, oldAdmin.PublicKey)
		})

		require.Equal(t, oldAdmin.PublicKey, solanaChain.GetUpgradeAuthorityWallet().PublicKey)
	})

	// the subtests below assume newUpgradeAuthority holds the role
	require.True(t, t.Run("Set upgrade authority - rotate upgrade authority", func(t *testing.T) {
		require.NoError(t, solanaChain.SetUpgradeAuthority(ctx, oldAdmin, newUpgradeAuthority))
		requireUpgradeAuthority(t, newUpgradeAuthority.PublicKey)
		// the bridge admin does not follow the upgrade authority
		requireAdmin(t, newAdmin.PublicKey)
	}), "Set upgrade authority - rotate upgrade authority failed")

	t.Run("Set upgrade authority - previous upgrade authority is rejected", func(t *testing.T) {
		err := solanaChain.UpgradeProgramWithKeys(ctx, newAdmin, oldAdmin)
		require.Error(t, err)

		err = solanaChain.SetUpgradeAuthority(ctx, oldAdmin, newFundedWallet(t))
		require.Error(t, err)

		requireUpgradeAuthority(t, newUpgradeAuthority.PublicKey)
	})

	t.Run("Set upgrade authority - new upgrade authority upgrades the program", func(t *testing.T) {
		require.NoError(t, solanaChain.UpgradeProgramWithKeys(ctx, newAdmin, newUpgradeAuthority))

		version, err := solanaChain.GetProgramVersion(ctx)
		require.NoError(t, err)
		require.Equal(t, cardanofw.SolanaProgramUpgradeVersion, version)
		requireUpgradeAuthority(t, newUpgradeAuthority.PublicKey)
	})

	testFunc()
}

func Test_SkylineSolana_RenameMintBurnToken(t *testing.T) {
	if cardanofw.ShouldSkipE2RRedundantTests() {
		t.Skip()
	}

	const (
		tokenID   = cardanofw.SAP3XTokenID
		newName   = "Solana AP3X Token"
		newSymbol = "solAP3X"

		programIDFlag   = "--program-id"
		adminKeyFlag    = "--admin-key"
		tokenIDFlag     = "--token-id"
		tokenNameFlag   = "--token-name"
		tokenSymbolFlag = "--token-symbol"
	)

	ctx := t.Context()
	solanaConfig := cardanofw.NewSolanaChainConfig(true)
	vectorConfig := cardanofw.NewVectorChainConfig(map[uint16]string{
		cardanofw.ASOLTokenID: cardanofw.ASOLTokenName,
	})
	apex := cardanofw.SetupAndRunSkylineBridge(t, ctx,
		cardanofw.WithSolanaConfig(solanaConfig), cardanofw.WithVectorConfig(vectorConfig), cardanofw.WithUserCnt(1))
	chain := apex.GetChainMust(t, cardanofw.ChainIDSolana).(*cardanofw.TestSolanaChain)
	provider, err := chain.GetTxProvider()
	require.NoError(t, err)
	mint, err := solana.PublicKeyFromBase58(solanaConfig.TokensMint[tokenID])
	require.NoError(t, err)
	metadata, _, err := solana.FindTokenMetadataAddress(mint)
	require.NoError(t, err)

	checkMetadata := func(t *testing.T, name, symbol string) {
		t.Helper()

		account, err := provider.GetAccountInfo(ctx, metadata)
		require.NoError(t, err)
		require.Equal(t, solana.TokenMetadataProgramID, account.Value.Owner)

		// Decode the Metaplex Metadata account through its two NUL-padded display fields.
		var fields struct {
			Key             uint8
			UpdateAuthority solana.PublicKey
			Mint            solana.PublicKey
			Name            string
			Symbol          string
		}

		require.NoError(t, bin.NewBorshDecoder(account.GetBinary()).Decode(&fields))
		require.Equal(t, mint, fields.Mint)
		require.Equal(t, name, strings.TrimRight(fields.Name, "\x00"))
		require.Equal(t, symbol, strings.TrimRight(fields.Symbol, "\x00"))
	}
	checkMetadata(t, cardanofw.SAP3XTokenName, cardanofw.SAP3XTokenName)

	user := apex.Users[0]
	amount := cardanofw.ApexToWei(big.NewInt(1))

	t.Run("Before renaming: Vector AP3X -> Solana sAP3X", func(t *testing.T) {
		e2ehelper.ExecuteSingleBridging(t, ctx, apex, user, user,
			cardanofw.ChainIDVector, cardanofw.ChainIDSolana, amount, cardanofw.AP3XTokenID, true)
	})

	adminKey, cleanupAdmin, err := cardanofw.TempSolanaKeypairFile(chain.GetAdminWallet().PrivateKey)
	require.NoError(t, err)
	t.Cleanup(cleanupAdmin)

	userKey, cleanupUser, err := cardanofw.TempSolanaKeypairFile(apex.Users[0].SolanaWallet.PrivateKey)
	require.NoError(t, err)
	t.Cleanup(cleanupUser)

	keyDir := t.TempDir()
	malformedKey := filepath.Join(keyDir, "malformed.json")
	require.NoError(t, os.WriteFile(malformedKey, []byte("[]"), 0600))

	validFlags := map[string]string{
		"--url":         apex.SolanaInfo.JSONRPCAddr,
		programIDFlag:   skyline_program.ProgramID.String(),
		adminKeyFlag:    adminKey,
		tokenIDFlag:     strconv.Itoa(int(tokenID)),
		tokenNameFlag:   newName,
		tokenSymbolFlag: newSymbol,
	}

	rename := func(flags map[string]string) error {
		args := make([]string, 0, 2+2*len(flags))
		args = append(args, "deploy-solana", "rename-mint-burn-token")

		for flag, value := range flags {
			args = append(args, flag, value)
		}

		return cardanofw.RunCommandContext(ctx, cardanofw.ResolveApexBridgeBinary(), args, io.Discard)
	}

	for _, tc := range []struct {
		scenario, flag, value, wantError string
	}{
		{"empty name", tokenNameFlag, "", "token name not specified"},
		{"name over 32 bytes", tokenNameFlag, strings.Repeat("界", 11), "token name is 33 bytes"},
		{"empty symbol", tokenSymbolFlag, "", "token symbol not specified"},
		{"symbol over 10 bytes", tokenSymbolFlag, strings.Repeat("é", 5) + "A", "token symbol is 11 bytes"},
		{"zero token ID", tokenIDFlag, "0", "token ID must be greater than 0"},
		{"out of range token ID", tokenIDFlag, "65536", "value out of range"},
		{"unregistered token", tokenIDFlag, "65535", "token registry for ID 65535: not found"},
		{"lock/unlock token", tokenIDFlag, strconv.Itoa(int(cardanofw.WSOLTokenID)), "does not identify a registered mint/burn token"},
		{"missing admin key", adminKeyFlag, "", "specify at least one"},
		{"nonexistent admin key", adminKeyFlag, filepath.Join(keyDir, "missing.json"), "admin key file does not exist"},
		{"malformed admin key", adminKeyFlag, malformedKey, "failed to load admin key"},
		{"conflicting admin flags", "--key-config", malformedKey, "none of the others can be"},
		{"unauthorized funded signer", adminKeyFlag, userKey, "Unauthorized"},
		{"missing program ID", programIDFlag, "", "program ID not specified"},
		{"invalid program ID", programIDFlag, "invalid!", "invalid program ID"},
		{"wrong program", programIDFlag, solana.SystemProgramID.String(), "token registry for ID " + validFlags[tokenIDFlag] + ": not found"},
		{"invalid RPC URL", "--url", "missing-scheme", "invalid --url"},
		{"zero confirmation timeout", "--confirmation-timeout-seconds", "0", "confirmation timeout must be greater than 0"},
	} {
		t.Run(tc.scenario, func(t *testing.T) {
			flags := maps.Clone(validFlags)
			flags[tc.flag] = tc.value
			require.ErrorContains(t, rename(flags), tc.wantError)
			checkMetadata(t, cardanofw.SAP3XTokenName, cardanofw.SAP3XTokenName)
		})
	}

	require.NoError(t, rename(validFlags))
	checkMetadata(t, newName, newSymbol)

	t.Run("After renaming: Solana solAP3X -> Vector AP3X", func(t *testing.T) {
		e2ehelper.ExecuteSingleBridging(t, ctx, apex, user, user,
			cardanofw.ChainIDSolana, cardanofw.ChainIDVector, amount, tokenID, true)
	})
}

func Test_SkylineSolana_LockUnlockTokenFlow(t *testing.T) {
	const (
		apiKey = "test_api_key"
	)

	ctx, cncl := context.WithCancel(context.Background())
	defer cncl()

	primeConfig, cardanoConfig := cardanofw.NewPrimeChainConfig(), cardanofw.NewCardanoChainConfig(true)
	vectorConfig := cardanofw.NewVectorChainConfig(map[uint16]string{
		cardanofw.ASOLTokenID:  cardanofw.ASOLTokenName,
		cardanofw.USDTTokenID:  cardanofw.USDTTokenName,
		cardanofw.SAP3XTokenID: cardanofw.SAP3XTokenName,
	})
	nexusConfig := cardanofw.NewNexusChainConfig(true)

	solanaConfig := cardanofw.NewSolanaChainConfig(true)
	solanaConfig.LockUnlockTokens[cardanofw.SAP3XTokenID] = cardanofw.SAP3XTokenName
	delete(solanaConfig.MintableTokens, cardanofw.SAP3XTokenID)

	apex := cardanofw.SetupAndRunSkylineBridge(
		t, ctx,
		cardanofw.WithAPIKey(apiKey),
		cardanofw.WithCardanoConfig(cardanoConfig),
		cardanofw.WithPrimeConfig(primeConfig),
		cardanofw.WithVectorConfig(vectorConfig),
		cardanofw.WithSolanaConfig(solanaConfig),
		cardanofw.WithNexusConfig(nexusConfig),
		cardanofw.WithUserCnt(1),
	)

	defer require.True(t, apex.ApexBridgeProcessesRunning())

	t.Run("Vector AP3X -> Solana sAP3X", func(t *testing.T) {
		e2ehelper.ExecuteSingleBridging(
			t, ctx, apex, apex.Users[0], apex.Users[0], cardanofw.ChainIDVector, cardanofw.ChainIDSolana, cardanofw.ApexToWei(big.NewInt(1)),
			cardanofw.AP3XTokenID, true, e2ehelper.WithTimeoutConfig(
				e2ehelper.NewTimeoutConfig(
					e2ehelper.WithBridgingRetryWaitTime(10*time.Second),
					e2ehelper.WithBridgingNumRetries(150),
				),
			))
	})

	t.Run("Solana sAP3X -> Vector AP3X", func(t *testing.T) {
		e2ehelper.ExecuteSingleBridging(
			t, ctx, apex, apex.Users[0], apex.Users[0], cardanofw.ChainIDSolana, cardanofw.ChainIDVector, cardanofw.ApexToWei(big.NewInt(1)),
			cardanofw.SAP3XTokenID, true)
	})

	t.Run("Nexus AP3X -> Solana sAP3X", func(t *testing.T) {
		e2ehelper.ExecuteSingleBridging(
			t, ctx, apex, apex.Users[0], apex.Users[0], cardanofw.ChainIDNexus, cardanofw.ChainIDSolana, cardanofw.ApexToWei(big.NewInt(1)),
			cardanofw.AP3XTokenID, true)
	})

	t.Run("Solana sAP3X -> Nexus AP3X", func(t *testing.T) {
		e2ehelper.ExecuteSingleBridging(
			t, ctx, apex, apex.Users[0], apex.Users[0], cardanofw.ChainIDSolana, cardanofw.ChainIDNexus, cardanofw.ApexToWei(big.NewInt(1)),
			cardanofw.SAP3XTokenID, true)
	})
}

func Test_SkylineSolana_ZeroFeeForRelayerBridging(t *testing.T) {
	if cardanofw.ShouldSkipE2RRedundantTests() {
		t.Skip()
	}

	const (
		apiKey = "test_api_key"
	)

	ctx, cncl := context.WithCancel(context.Background())
	defer cncl()

	primeConfig, cardanoConfig := cardanofw.NewPrimeChainConfig(), cardanofw.NewCardanoChainConfig(true)
	vectorConfig := cardanofw.NewVectorChainConfig(map[uint16]string{
		cardanofw.ASOLTokenID:  cardanofw.ASOLTokenName,
		cardanofw.USDTTokenID:  cardanofw.USDTTokenName,
		cardanofw.SAP3XTokenID: cardanofw.SAP3XTokenName,
	})
	nexusConfig := cardanofw.NewNexusChainConfig(true)

	solanaConfig := cardanofw.NewSolanaChainConfig(true)
	solanaConfig.MinFeeForBriding = big.NewInt(0)

	apex := cardanofw.SetupAndRunSkylineBridge(
		t, ctx,
		cardanofw.WithAPIKey(apiKey),
		cardanofw.WithCardanoConfig(cardanoConfig),
		cardanofw.WithPrimeConfig(primeConfig),
		cardanofw.WithVectorConfig(vectorConfig),
		cardanofw.WithSolanaConfig(solanaConfig),
		cardanofw.WithNexusConfig(nexusConfig),
		cardanofw.WithUserCnt(1),
	)

	defer require.True(t, apex.ApexBridgeProcessesRunning())

	relayerUser := &cardanofw.TestApexUser{
		HasSolanaWallet: true,
		SolanaAddress:   apex.SolanaInfo.RelayerAddress,
	}

	relayerBalance, err := apex.GetBalance(ctx, relayerUser, cardanofw.ChainIDSolana)
	require.NoError(t, err)

	fmt.Println("relayer balance before bridging: ", relayerBalance)

	e2ehelper.ExecuteSingleBridging(
		t, ctx, apex, apex.Users[0], apex.Users[0], cardanofw.ChainIDVector, cardanofw.ChainIDSolana, cardanofw.ApexToWei(big.NewInt(1)),
		cardanofw.AP3XTokenID, true, e2ehelper.WithTimeoutConfig(
			e2ehelper.NewTimeoutConfig(
				e2ehelper.WithBridgingRetryWaitTime(10*time.Second),
				e2ehelper.WithBridgingNumRetries(150),
			),
		))

	relayerBalanceAfter, err := apex.GetBalance(ctx, relayerUser, cardanofw.ChainIDSolana)
	require.NoError(t, err)
	require.NoError(t, err)

	fmt.Println("relayer balance after bridging: ", relayerBalanceAfter)

	require.Greater(t, relayerBalance["lovelace"].Uint64(), relayerBalanceAfter["lovelace"].Uint64())
}

func Test_SkylineSolana_ValidScenarios(t *testing.T) {
	if cardanofw.ShouldSkipE2RRedundantTests() {
		t.Skip()
	}

	type bridgingRequest struct {
		src             string
		dest            string
		sender          *cardanofw.TestApexUser
		srcTokenID      uint16
		isValid         bool
		srcMinterWallet *cardanowallet.Wallet
	}

	const (
		apiKey  = "test_api_key"
		userCnt = 9
	)

	ctx, cncl := context.WithCancel(context.Background())
	defer cncl()

	primeConfig, cardanoConfig := cardanofw.NewPrimeChainConfig(), cardanofw.NewCardanoChainConfig(true)
	vectorConfig := cardanofw.NewVectorChainConfig(map[uint16]string{
		cardanofw.ASOLTokenID:  cardanofw.ASOLTokenName,
		cardanofw.USDTTokenID:  cardanofw.USDTTokenName,
		cardanofw.SAP3XTokenID: cardanofw.SAP3XTokenName,
	})
	nexusConfig := cardanofw.NewNexusChainConfig(true)

	solanaConfig := cardanofw.NewSolanaChainConfig(true)
	tokenFundAmountSol := cardanofw.LamportToWei(cardanofw.SolanaToLamport(big.NewInt(10000)))
	solanaConfig.FundAmount = tokenFundAmountSol

	apex := cardanofw.SetupAndRunSkylineBridge(
		t, ctx,
		cardanofw.WithAPIKey(apiKey),
		cardanofw.WithCardanoConfig(cardanoConfig),
		cardanofw.WithPrimeConfig(primeConfig),
		cardanofw.WithVectorConfig(vectorConfig),
		cardanofw.WithSolanaConfig(solanaConfig),
		cardanofw.WithNexusConfig(nexusConfig),
		cardanofw.WithUserCnt(userCnt),
	)

	defer require.True(t, apex.ApexBridgeProcessesRunning())

	fundingPassed := t.Run("funding stage", func(t *testing.T) {
		// fund tokens that cannot be minted directly on the solana chain
		tokenAmount := cardanofw.ApexToWei(new(big.Int).Mul(big.NewInt(int64(userCnt)), big.NewInt(400_000_000)))
		bridgeAmount := cardanofw.ApexToWei(big.NewInt(1_000_000))
		bridgeAmountSol := cardanofw.SolanaToWei(big.NewInt(2000))

		var wg sync.WaitGroup

		errCh := make(chan error, 3)

		wg.Add(2)

		go func() {
			defer wg.Done()

			_, err := cardanofw.FundUserWithToken(ctx, apex, cardanofw.ChainIDVector,
				apex.VectorInfo.GenesisWallet, apex.Users[0], cardanofw.VSTokenName,
				tokenAmount, cardanofw.ApexToWei(big.NewInt(20)), tokenAmount)
			if err != nil {
				errCh <- fmt.Errorf("vector funding failed: %w", err)
			}
		}()

		go func() {
			defer wg.Done()

			nexusChain := apex.GetChainMust(t, cardanofw.ChainIDNexus).(*cardanofw.TestEVMChain)

			err := nexusChain.FundUsersWithToken(apex.Users[0].GetAddress(cardanofw.ChainIDNexus), tokenAmount, cardanofw.NSTokenID)
			if err != nil {
				errCh <- fmt.Errorf("nexus funding failed: %w", err)
			}
		}()

		wg.Wait()
		close(errCh)

		for err := range errCh {
			require.NoError(t, err)
		}

		lenUsers := len(apex.Users) - 1

		for i, user := range apex.Users {
			wg.Add(4)

			go func() {
				defer wg.Done()

				e2ehelper.ExecuteSingleBridging(
					t, ctx, apex, apex.Users[0], user, cardanofw.ChainIDVector, cardanofw.ChainIDSolana, bridgeAmount,
					cardanofw.VSTokenID, false, e2ehelper.WithTimeoutConfig(
						e2ehelper.NewTimeoutConfig(
							e2ehelper.WithBridgingRetryWaitTime(10*time.Second),
							e2ehelper.WithBridgingNumRetries(150),
						)),
				)
			}()

			go func() {
				defer wg.Done()

				e2ehelper.ExecuteSingleBridging(
					t, ctx, apex, apex.Users[0], user, cardanofw.ChainIDNexus, cardanofw.ChainIDSolana, bridgeAmount,
					cardanofw.NSTokenID, false, e2ehelper.WithTimeoutConfig(
						e2ehelper.NewTimeoutConfig(
							e2ehelper.WithBridgingRetryWaitTime(10*time.Second),
							e2ehelper.WithBridgingNumRetries(150),
						)),
				)
			}()

			go func() {
				defer wg.Done()

				e2ehelper.ExecuteSingleBridging(
					t, ctx, apex, apex.Users[i], apex.Users[i], cardanofw.ChainIDSolana, cardanofw.ChainIDVector, bridgeAmountSol,
					cardanofw.WSOLTokenID, false, e2ehelper.WithTimeoutConfig(
						e2ehelper.NewTimeoutConfig(
							e2ehelper.WithBridgingRetryWaitTime(10*time.Second),
							e2ehelper.WithBridgingNumRetries(150),
						)),
				)
			}()

			go func() {
				defer wg.Done()

				e2ehelper.ExecuteSingleBridging(
					t, ctx, apex, apex.Users[lenUsers-i], apex.Users[lenUsers-i], cardanofw.ChainIDSolana, cardanofw.ChainIDNexus, bridgeAmountSol,
					cardanofw.WSOLTokenID, false, e2ehelper.WithTimeoutConfig(
						e2ehelper.NewTimeoutConfig(
							e2ehelper.WithBridgingRetryWaitTime(10*time.Second),
							e2ehelper.WithBridgingNumRetries(150),
						)),
				)
			}()

			wg.Wait()

			fmt.Println("Fund round ", i+1, " completed")
		}
	})

	if !fundingPassed {
		fmt.Println("funding stage failed, stoping the test")
		t.FailNow()
	}

	var (
		bridgingRequests = []bridgingRequest{
			{src: cardanofw.ChainIDSolana, dest: cardanofw.ChainIDVector, sender: apex.Users[1], srcTokenID: cardanofw.WSOLTokenID, isValid: true},
			{src: cardanofw.ChainIDVector, dest: cardanofw.ChainIDSolana, sender: apex.Users[2], srcTokenID: cardanofw.ASOLTokenID, isValid: true},
			{src: cardanofw.ChainIDSolana, dest: cardanofw.ChainIDNexus, sender: apex.Users[3], srcTokenID: cardanofw.WSOLTokenID, isValid: true},
			{src: cardanofw.ChainIDNexus, dest: cardanofw.ChainIDSolana, sender: apex.Users[4], srcTokenID: cardanofw.ASOLTokenID, isValid: true},
			{src: cardanofw.ChainIDSolana, dest: cardanofw.ChainIDVector, sender: apex.Users[5], srcTokenID: cardanofw.VSTokenID, isValid: true},
			{src: cardanofw.ChainIDVector, dest: cardanofw.ChainIDSolana, sender: apex.Users[6], srcTokenID: cardanofw.VSTokenID, isValid: true, srcMinterWallet: apex.VectorInfo.GenesisWallet},
			{src: cardanofw.ChainIDSolana, dest: cardanofw.ChainIDNexus, sender: apex.Users[7], srcTokenID: cardanofw.NSTokenID, isValid: true},
			{src: cardanofw.ChainIDNexus, dest: cardanofw.ChainIDSolana, sender: apex.Users[8], srcTokenID: cardanofw.NSTokenID, isValid: true},
		}
	)

	bridgingAmount := cardanofw.ApexToWei(big.NewInt(1))
	//nolint:dupl
	t.Run("1. Wait for each submit", func(t *testing.T) {
		for idx, br := range bridgingRequests {
			fmt.Printf("1.%d %s -> %s - tokenID: %d\n", idx+1, br.src, br.dest, br.srcTokenID)

			t.Cleanup(func() {
				apex.ResetIndexers()
			})

			const (
				instances = 5
			)

			fundAmount := new(big.Int).Mul(bridgingAmount, big.NewInt(int64(instances)))

			if br.src == cardanofw.ChainIDVector && br.srcTokenID == cardanofw.VSTokenID {
				_, err := cardanofw.FundUserWithToken(ctx, apex, cardanofw.ChainIDVector,
					apex.VectorInfo.GenesisWallet, br.sender, cardanofw.VSTokenName,
					fundAmount, cardanofw.ApexToWei(big.NewInt(1)), fundAmount)
				require.NoError(t, err)
			}

			if br.src == cardanofw.ChainIDNexus && br.srcTokenID == cardanofw.NSTokenID {
				nexusChain := apex.GetChainMust(t, cardanofw.ChainIDNexus).(*cardanofw.TestEVMChain)
				err := nexusChain.FundUsersWithToken(br.sender.GetAddress(cardanofw.ChainIDNexus), fundAmount, br.srcTokenID)
				require.NoError(t, err)
			}

			e2ehelper.ExecuteBridgingOneByOneWaitOnOtherSide(
				t, ctx, apex, instances, br.sender, br.src, br.dest, bridgingAmount,
				br.srcTokenID)
		}
	})

	//nolint:dupl
	t.Run("2. One by one", func(t *testing.T) {
		for idx, br := range bridgingRequests {
			fmt.Printf("2.%d %s -> %s - tokenID: %d\n", idx+1, br.src, br.dest, br.srcTokenID)

			t.Cleanup(func() {
				apex.ResetIndexers()
			})

			const (
				instances = 5
			)

			fundAmount := new(big.Int).Mul(bridgingAmount, big.NewInt(int64(instances)))

			if br.src == cardanofw.ChainIDVector && br.srcTokenID == cardanofw.VSTokenID {
				_, err := cardanofw.FundUserWithToken(ctx, apex, cardanofw.ChainIDVector,
					apex.VectorInfo.GenesisWallet, br.sender, cardanofw.VSTokenName,
					fundAmount, cardanofw.ApexToWei(big.NewInt(1)), fundAmount)
				require.NoError(t, err)
			}

			if br.src == cardanofw.ChainIDNexus && br.srcTokenID == cardanofw.NSTokenID {
				nexusChain := apex.GetChainMust(t, cardanofw.ChainIDNexus).(*cardanofw.TestEVMChain)
				err := nexusChain.FundUsersWithToken(br.sender.GetAddress(cardanofw.ChainIDNexus), fundAmount, br.srcTokenID)
				require.NoError(t, err)
			}

			e2ehelper.ExecuteBridgingWaitAfterSubmits(
				t, ctx, apex, instances, br.sender, br.src, br.dest, bridgingAmount,
				br.srcTokenID)
		}
	})

	user := apex.Users[len(apex.Users)-1]

	t.Run("3. Parallel bridging tests", func(t *testing.T) {
		if cardanofw.ShouldSkipE2RRedundantTests() || !fundingPassed {
			t.Skip()
		}

		const (
			instances        = 5
			txCountPerSender = 1
		)

		for idx, br := range bridgingRequests {
			fmt.Printf("3.%d %s -> %s - srcTokenID: %d\n", idx+1, br.src, br.dest, br.srcTokenID)

			fundAmount := new(big.Int).Mul(bridgingAmount, big.NewInt(int64(txCountPerSender)))

			if br.src == cardanofw.ChainIDVector && br.srcTokenID == cardanofw.VSTokenID {
				for i := range instances {
					_, err := cardanofw.FundUserWithToken(ctx, apex, cardanofw.ChainIDVector,
						apex.VectorInfo.GenesisWallet, apex.Users[i], cardanofw.VSTokenName,
						fundAmount, cardanofw.ApexToWei(big.NewInt(1)), fundAmount)
					require.NoError(t, err)
				}
			}

			if br.src == cardanofw.ChainIDNexus && br.srcTokenID == cardanofw.NSTokenID {
				nexusChain := apex.GetChainMust(t, cardanofw.ChainIDNexus).(*cardanofw.TestEVMChain)
				for i := range instances {
					err := nexusChain.FundUsersWithToken(apex.Users[i].GetAddress(cardanofw.ChainIDNexus), fundAmount, br.srcTokenID)
					require.NoError(t, err)
				}
			}

			e2ehelper.ExecuteBridging(
				t, ctx, apex, txCountPerSender, apex.Users[:instances], []*cardanofw.TestApexUser{user},
				[]string{br.src},
				map[string][]string{
					br.src: {br.dest},
				},
				map[e2ehelper.SrcDstChainPair]uint16{
					e2ehelper.NewChainPair(br.src, br.dest): br.srcTokenID,
				},
				bridgingAmount)
		}
	})

	t.Run("4. Sequential bridging tests", func(t *testing.T) {
		if cardanofw.ShouldSkipE2RRedundantTests() || !fundingPassed {
			t.Skip()
		}

		const (
			sequentialInstances = 5
			receivers           = 1
		)

		for idx, br := range bridgingRequests {
			fmt.Printf("4.%d %s -> %s - srcTokenID: %d\n", idx+1, br.src, br.dest, br.srcTokenID)

			fundAmount := new(big.Int).Mul(bridgingAmount, big.NewInt(int64(sequentialInstances)))

			if br.src == cardanofw.ChainIDVector && br.srcTokenID == cardanofw.VSTokenID {
				for i := range sequentialInstances {
					_, err := cardanofw.FundUserWithToken(ctx, apex, cardanofw.ChainIDVector,
						apex.VectorInfo.GenesisWallet, apex.Users[i], cardanofw.VSTokenName,
						fundAmount, cardanofw.ApexToWei(big.NewInt(1)), fundAmount)
					require.NoError(t, err)
				}
			}

			if br.src == cardanofw.ChainIDNexus && br.srcTokenID == cardanofw.NSTokenID {
				nexusChain := apex.GetChainMust(t, cardanofw.ChainIDNexus).(*cardanofw.TestEVMChain)
				for i := range sequentialInstances {
					err := nexusChain.FundUsersWithToken(apex.Users[i].GetAddress(cardanofw.ChainIDNexus), fundAmount, br.srcTokenID)
					require.NoError(t, err)
				}
			}

			e2ehelper.ExecuteBridging(
				t, ctx, apex, sequentialInstances,
				apex.Users[:sequentialInstances],
				apex.Users[:receivers],
				[]string{br.src},
				map[string][]string{
					br.src: {br.dest},
				},
				map[e2ehelper.SrcDstChainPair]uint16{
					e2ehelper.NewChainPair(br.src, br.dest): br.srcTokenID,
				},
				bridgingAmount,
			)
		}
	})

	getBridgingRequests := func(bridgingRequests []bridgingRequest) []e2ehelper.BridgingDirectionConfig {
		res := make([]e2ehelper.BridgingDirectionConfig, len(bridgingRequests))
		for i, br := range bridgingRequests {
			res[i] = e2ehelper.BridgingDirectionConfig{
				SrcChain:   br.src,
				DstChain:   br.dest,
				SrcTokenID: br.srcTokenID,
			}
		}

		return res
	}

	t.Run("5. All directions parallel", func(t *testing.T) {
		if cardanofw.ShouldSkipE2RRedundantTests() || !fundingPassed {
			t.Skip()
		}

		const (
			instances        = 5
			txCountPerSender = 1
		)

		fundAmount := new(big.Int).Mul(bridgingAmount, big.NewInt(int64(txCountPerSender)))
		for i := range instances {
			_, err := cardanofw.FundUserWithToken(ctx, apex, cardanofw.ChainIDVector,
				apex.VectorInfo.GenesisWallet, apex.Users[i], cardanofw.VSTokenName,
				fundAmount, cardanofw.ApexToWei(big.NewInt(1)), fundAmount)
			require.NoError(t, err)
		}

		nexusChain := apex.GetChainMust(t, cardanofw.ChainIDNexus).(*cardanofw.TestEVMChain)
		for i := range instances {
			err := nexusChain.FundUsersWithToken(apex.Users[i].GetAddress(cardanofw.ChainIDNexus), fundAmount, cardanofw.NSTokenID)
			require.NoError(t, err)
		}

		e2ehelper.ExecuteBridgingExtended(
			t, ctx, apex, txCountPerSender,
			apex.Users[:instances],
			[]*cardanofw.TestApexUser{user},
			getBridgingRequests(bridgingRequests),
			bridgingAmount,
			e2ehelper.WithTimeoutConfig(e2ehelper.NewTimeoutConfig(
				e2ehelper.WithBridgingNumRetries(100),
				e2ehelper.WithBridgingRetryWaitTime(20*time.Second),
				e2ehelper.WithUnexpectedBridgesNumRetries(12),
				e2ehelper.WithUnexpectedBridgesRetryWaitTime(10*time.Second),
			)),
		)
	})

	t.Run("6. All directions sequential and parallel", func(t *testing.T) {
		const (
			instances = 5
		)

		fundAmount := new(big.Int).Mul(bridgingAmount, big.NewInt(int64(instances)))
		for i := range instances {
			_, err := cardanofw.FundUserWithToken(ctx, apex, cardanofw.ChainIDVector,
				apex.VectorInfo.GenesisWallet, apex.Users[i], cardanofw.VSTokenName,
				fundAmount, cardanofw.ApexToWei(big.NewInt(1)), fundAmount)
			require.NoError(t, err)
		}

		nexusChain := apex.GetChainMust(t, cardanofw.ChainIDNexus).(*cardanofw.TestEVMChain)
		for i := range instances {
			err := nexusChain.FundUsersWithToken(apex.Users[i].GetAddress(cardanofw.ChainIDNexus), fundAmount, cardanofw.NSTokenID)
			require.NoError(t, err)
		}

		e2ehelper.ExecuteBridgingExtended(
			t, ctx, apex, instances,
			apex.Users[:instances],
			[]*cardanofw.TestApexUser{user},
			getBridgingRequests(bridgingRequests),
			bridgingAmount,
			e2ehelper.WithTimeoutConfig(e2ehelper.NewTimeoutConfig(
				e2ehelper.WithBridgingNumRetries(120),
				e2ehelper.WithBridgingRetryWaitTime(30*time.Second),
				e2ehelper.WithUnexpectedBridgesNumRetries(12),
				e2ehelper.WithUnexpectedBridgesRetryWaitTime(10*time.Second),
			)),
		)
	})
}

func Test_SkylineSolana_InvalidScenarios(t *testing.T) {
	const (
		apiKey           = "test_api_key"
		maxWaitTimeSec   = 600
		retryIntervalSec = 10
	)

	ctx, cncl := context.WithCancel(context.Background())
	defer cncl()

	primeConfig, cardanoConfig := cardanofw.NewPrimeChainConfig(), cardanofw.NewCardanoChainConfig(true)
	vectorConfig := cardanofw.NewVectorChainConfig(map[uint16]string{
		cardanofw.ASOLTokenID: cardanofw.ASOLTokenName,
		cardanofw.USDTTokenID: cardanofw.USDTTokenName,
	})
	nexusConfig := cardanofw.NewNexusChainConfig(true)

	solanaConfig := cardanofw.NewSolanaChainConfig(true)

	apex := cardanofw.SetupAndRunSkylineBridge(
		t, ctx,
		cardanofw.WithAPIKey(apiKey),
		cardanofw.WithCardanoConfig(cardanoConfig),
		cardanofw.WithPrimeConfig(primeConfig),
		cardanofw.WithVectorConfig(vectorConfig),
		cardanofw.WithSolanaConfig(solanaConfig),
		cardanofw.WithNexusConfig(nexusConfig),
		cardanofw.WithUserCnt(2),
	)

	defer require.True(t, apex.ApexBridgeProcessesRunning())

	user := apex.Users[0]

	solanaChain := apex.GetChainMust(t, cardanofw.ChainIDSolana).(*cardanofw.TestSolanaChain)

	wallet, err := solanawallet.NewWallet()
	require.NoError(t, err)

	sendAmount := cardanofw.LamportToWei(solanaConfig.MinBridgingAmount)

	nowSOLUser := &cardanofw.TestApexUser{
		HasSolanaWallet: true,
		SolanaAddress:   wallet.PublicKey.String(),
		SolanaWallet:    wallet,
	}

	_, err = solanaChain.SendTx(ctx, user.SolanaWallet.PrivateKey.String(), []byte{}, []cardanofw.GenericTxReceiver{
		{
			Addr:         nowSOLUser.SolanaAddress,
			Amount:       cardanofw.SolanaToWei(big.NewInt(5)),
			NativeTokens: nil,
		},
	}, 0)
	require.NoError(t, err)

	t.Run("1. user has no wSOL", func(t *testing.T) {
		_, err := solanaChain.BridgingRequest(cardanofw.BridgingRequestParams{
			Ctx:            ctx,
			DestChainID:    cardanofw.ChainIDVector,
			PrivateKey:     nowSOLUser.SolanaWallet.PrivateKey.String(),
			ChainIDsConfig: "",
			Receivers: map[string]cardanofw.ReceiverAmount{
				user.GetAddress(cardanofw.ChainIDVector): {
					TokenID: cardanofw.WSOLTokenID,
					Amount:  sendAmount,
				},
			},
			FeeAmount:      solanaConfig.MinBridgingFee,
			OperationFee:   solanaConfig.MinOperationFee,
			IsCurrencySrc:  false,
			IsCurrencyDest: false,
		})
		require.Error(t, err)
		require.ErrorContains(t, err, "AccountNotInitialized")
	})

	t.Run("2. amount is less than min bridging amount", func(t *testing.T) {
		_, err := solanaChain.BridgingRequest(cardanofw.BridgingRequestParams{
			Ctx:            ctx,
			DestChainID:    cardanofw.ChainIDVector,
			PrivateKey:     user.SolanaWallet.PrivateKey.String(),
			ChainIDsConfig: "",
			Receivers: map[string]cardanofw.ReceiverAmount{
				user.GetAddress(cardanofw.ChainIDVector): {
					TokenID: cardanofw.WSOLTokenID,
					Amount:  cardanofw.LamportToWei(new(big.Int).Sub(solanaConfig.MinBridgingAmount, big.NewInt(1))),
				},
			},
			FeeAmount:      solanaConfig.MinBridgingFee,
			OperationFee:   solanaConfig.MinOperationFee,
			IsCurrencySrc:  false,
			IsCurrencyDest: false,
		})
		require.Error(t, err)
		require.ErrorContains(t, err, "BridgingAmountTooLow")
	})

	t.Run("3. insufficient fee", func(t *testing.T) {
		_, err := solanaChain.BridgingRequest(cardanofw.BridgingRequestParams{
			Ctx:            ctx,
			DestChainID:    cardanofw.ChainIDVector,
			PrivateKey:     user.SolanaWallet.PrivateKey.String(),
			ChainIDsConfig: "",
			Receivers: map[string]cardanofw.ReceiverAmount{
				user.GetAddress(cardanofw.ChainIDVector): {
					TokenID: cardanofw.WSOLTokenID,
					Amount:  cardanofw.SolanaToWei(big.NewInt(1)),
				},
			},
			FeeAmount:      new(big.Int).Sub(solanaConfig.MinBridgingFee, big.NewInt(1)),
			OperationFee:   solanaConfig.MinOperationFee,
			IsCurrencySrc:  false,
			IsCurrencyDest: false,
		})
		require.Error(t, err)
		require.ErrorContains(t, err, "InsufficientFee")
	})

	t.Run("4. insufficient operation fee", func(t *testing.T) {
		_, err := solanaChain.BridgingRequest(cardanofw.BridgingRequestParams{
			Ctx:            ctx,
			DestChainID:    cardanofw.ChainIDVector,
			PrivateKey:     user.SolanaWallet.PrivateKey.String(),
			ChainIDsConfig: "",
			Receivers: map[string]cardanofw.ReceiverAmount{
				user.GetAddress(cardanofw.ChainIDVector): {
					TokenID: cardanofw.WSOLTokenID,
					Amount:  sendAmount,
				},
			},
			FeeAmount:      solanaConfig.MinBridgingFee,
			OperationFee:   new(big.Int).Sub(solanaConfig.MinOperationFee, big.NewInt(1)),
			IsCurrencySrc:  false,
			IsCurrencyDest: false,
		})
		require.Error(t, err)
		require.ErrorContains(t, err, "InsufficientFee")
	})

	t.Run("5. refund - invalid destination chain ID", func(t *testing.T) {
		userWSolBalance, err := apex.GetBalanceWithTokenName(ctx, user, cardanofw.ChainIDSolana, cardanofw.WSOLMintAddress)
		require.NoError(t, err)
		userSolBalance, err := apex.GetBalance(ctx, user, cardanofw.ChainIDSolana)
		require.NoError(t, err)
		fmt.Println("user SOL balance: ", cardanofw.WeiToLamport(userSolBalance[cardanowallet.AdaTokenName]))
		fmt.Println("user WSOL balance: ", cardanofw.WeiToLamport(userWSolBalance[cardanofw.WSOLMintAddress]))

		txSig, err := solanaChain.BridgingRequest(cardanofw.BridgingRequestParams{
			Ctx:            ctx,
			DestChainID:    "invalid",
			PrivateKey:     user.SolanaWallet.PrivateKey.String(),
			ChainIDsConfig: "",
			Receivers: map[string]cardanofw.ReceiverAmount{
				user.GetAddress(cardanofw.ChainIDVector): {
					TokenID: cardanofw.WSOLTokenID,
					Amount:  sendAmount,
				},
			},
			FeeAmount:      solanaConfig.MinBridgingFee,
			OperationFee:   solanaConfig.MinOperationFee,
			IsCurrencySrc:  false,
			IsCurrencyDest: false,
		})
		require.NoError(t, err)

		tokensInfo, err := apex.GetBridgingTokensInfo(cardanofw.ChainIDSolana, cardanofw.ChainIDVector, cardanofw.WSOLTokenID)
		require.NoError(t, err)

		waitForInvalidTestResultSol(t, ctx, apex, cardanofw.ChainIDSolana, tokensInfo, user, txSig, userWSolBalance, true, maxWaitTimeSec*2, retryIntervalSec)
		require.NoError(t, err)

		userWSolBalanceAfter, err := apex.GetBalanceWithTokenName(ctx, user, cardanofw.ChainIDSolana, cardanofw.WSOLMintAddress)
		require.NoError(t, err)
		userSolBalanceAfter, err := apex.GetBalance(ctx, user, cardanofw.ChainIDSolana)
		require.NoError(t, err)
		fmt.Println("user SOL balance after: ", cardanofw.WeiToLamport(userSolBalanceAfter[cardanowallet.AdaTokenName]))
		fmt.Println("user WSOL balance after: ", cardanofw.WeiToLamport(userWSolBalanceAfter[cardanofw.WSOLMintAddress]))
	})

	//nolint:dupl
	t.Run("6. refund - invalid destination address", func(t *testing.T) {
		userWSolBalance, err := apex.GetBalanceWithTokenName(ctx, user, cardanofw.ChainIDSolana, cardanofw.WSOLMintAddress)
		require.NoError(t, err)
		userSolBalance, err := apex.GetBalance(ctx, user, cardanofw.ChainIDSolana)
		require.NoError(t, err)
		fmt.Println("user SOL balance: ", cardanofw.WeiToLamport(userSolBalance[cardanowallet.AdaTokenName]))
		fmt.Println("user WSOL balance: ", cardanofw.WeiToLamport(userWSolBalance[cardanofw.WSOLMintAddress]))

		txSig, err := solanaChain.BridgingRequest(cardanofw.BridgingRequestParams{
			Ctx:            ctx,
			DestChainID:    cardanofw.ChainIDVector,
			PrivateKey:     user.SolanaWallet.PrivateKey.String(),
			ChainIDsConfig: "",
			Receivers: map[string]cardanofw.ReceiverAmount{
				user.GetAddress(cardanofw.ChainIDNexus): {
					TokenID: cardanofw.WSOLTokenID,
					Amount:  sendAmount,
				},
			},
			FeeAmount:      solanaConfig.MinBridgingFee,
			OperationFee:   solanaConfig.MinOperationFee,
			IsCurrencySrc:  false,
			IsCurrencyDest: false,
		})
		require.NoError(t, err)

		tokensInfo, err := apex.GetBridgingTokensInfo(cardanofw.ChainIDSolana, cardanofw.ChainIDVector, cardanofw.WSOLTokenID)
		require.NoError(t, err)

		waitForInvalidTestResultSol(t, ctx, apex, cardanofw.ChainIDSolana, tokensInfo, user, txSig, userWSolBalance, true, maxWaitTimeSec, retryIntervalSec)
		require.NoError(t, err)

		userWSolBalanceAfter, err := apex.GetBalanceWithTokenName(ctx, user, cardanofw.ChainIDSolana, cardanofw.WSOLMintAddress)
		require.NoError(t, err)
		userSolBalanceAfter, err := apex.GetBalance(ctx, user, cardanofw.ChainIDSolana)
		require.NoError(t, err)
		fmt.Println("user SOL balance after: ", cardanofw.WeiToLamport(userSolBalanceAfter[cardanowallet.AdaTokenName]))
		fmt.Println("user WSOL balance after: ", cardanofw.WeiToLamport(userWSolBalanceAfter[cardanofw.WSOLMintAddress]))
	})

	//nolint:dupl
	t.Run("7. refund - chain ID not in directions", func(t *testing.T) {
		userWSolBalance, err := apex.GetBalanceWithTokenName(ctx, user, cardanofw.ChainIDSolana, cardanofw.WSOLMintAddress)
		require.NoError(t, err)
		userSolBalance, err := apex.GetBalance(ctx, user, cardanofw.ChainIDSolana)
		require.NoError(t, err)
		fmt.Println("user SOL balance: ", cardanofw.WeiToLamport(userSolBalance[cardanowallet.AdaTokenName]))
		fmt.Println("user WSOL balance: ", cardanofw.WeiToLamport(userWSolBalance[cardanofw.WSOLMintAddress]))

		txSig, err := solanaChain.BridgingRequest(cardanofw.BridgingRequestParams{
			Ctx:            ctx,
			DestChainID:    cardanofw.ChainIDCardano,
			PrivateKey:     user.SolanaWallet.PrivateKey.String(),
			ChainIDsConfig: "",
			Receivers: map[string]cardanofw.ReceiverAmount{
				user.GetAddress(cardanofw.ChainIDCardano): {
					TokenID: cardanofw.WSOLTokenID,
					Amount:  sendAmount,
				},
			},
			FeeAmount:      solanaConfig.MinBridgingFee,
			OperationFee:   solanaConfig.MinOperationFee,
			IsCurrencySrc:  false,
			IsCurrencyDest: false,
		})
		require.NoError(t, err)

		tokensInfo, err := apex.GetBridgingTokensInfo(cardanofw.ChainIDSolana, cardanofw.ChainIDVector, cardanofw.WSOLTokenID)
		require.NoError(t, err)

		waitForInvalidTestResultSol(t, ctx, apex, cardanofw.ChainIDSolana, tokensInfo, user, txSig, userWSolBalance, true, maxWaitTimeSec, retryIntervalSec)
		require.NoError(t, err)

		userWSolBalanceAfter, err := apex.GetBalanceWithTokenName(ctx, user, cardanofw.ChainIDSolana, cardanofw.WSOLMintAddress)
		require.NoError(t, err)
		userSolBalanceAfter, err := apex.GetBalance(ctx, user, cardanofw.ChainIDSolana)
		require.NoError(t, err)
		fmt.Println("user SOL balance after: ", cardanofw.WeiToLamport(userSolBalanceAfter[cardanowallet.AdaTokenName]))
		fmt.Println("user WSOL balance after: ", cardanofw.WeiToLamport(userWSolBalanceAfter[cardanofw.WSOLMintAddress]))
	})

	t.Run("8. refund - wrong token for chain ID", func(t *testing.T) {
		nexusChain := apex.GetChainMust(t, cardanofw.ChainIDNexus).(*cardanofw.TestEVMChain)
		err = nexusChain.FundUsersWithToken(user.GetAddress(cardanofw.ChainIDNexus), cardanofw.DfmToWei(big.NewInt(400_000_000)), cardanofw.NSTokenID)
		require.NoError(t, err)

		e2ehelper.ExecuteSingleBridging(
			t, ctx, apex, user, user, cardanofw.ChainIDNexus, cardanofw.ChainIDSolana, cardanofw.ApexToWei(big.NewInt(1)),
			cardanofw.NSTokenID, true)

		nstokenMint, ok := apex.SolanaInfo.Tokens[cardanofw.NSTokenID]
		require.True(t, ok)

		userNSBalanceBefore, err := apex.GetBalanceWithTokenName(ctx, user, cardanofw.ChainIDSolana, nstokenMint.ChainSpecific)
		require.NoError(t, err)
		fmt.Println("user NS balance before: ", userNSBalanceBefore)

		txSig, err := solanaChain.BridgingRequest(cardanofw.BridgingRequestParams{
			Ctx:            ctx,
			DestChainID:    cardanofw.ChainIDVector,
			PrivateKey:     user.SolanaWallet.PrivateKey.String(),
			ChainIDsConfig: "",
			Receivers: map[string]cardanofw.ReceiverAmount{
				user.GetAddress(cardanofw.ChainIDVector): {
					TokenID: cardanofw.NSTokenID,
					Amount:  sendAmount,
				},
			},
			FeeAmount:      solanaConfig.MinBridgingFee,
			OperationFee:   solanaConfig.MinOperationFee,
			IsCurrencySrc:  false,
			IsCurrencyDest: false,
		})
		require.NoError(t, err)

		userNSBalanceAfter, err := apex.GetBalanceWithTokenName(ctx, user, cardanofw.ChainIDSolana, nstokenMint.ChainSpecific)
		require.NoError(t, err)
		fmt.Println("user NS balance after: ", userNSBalanceAfter)

		tokensInfo, err := apex.GetBridgingTokensInfo(cardanofw.ChainIDSolana, cardanofw.ChainIDNexus, cardanofw.NSTokenID)
		require.NoError(t, err)

		waitForInvalidTestResultSol(t, ctx, apex, cardanofw.ChainIDSolana, tokensInfo, user, txSig, userNSBalanceBefore, true, maxWaitTimeSec, retryIntervalSec)
		require.NoError(t, err)
	})

	t.Run("9. refund - more than one receiver from evm chain", func(t *testing.T) {
		nexusChain := apex.GetChainMust(t, cardanofw.ChainIDNexus).(*cardanofw.TestEVMChain)
		err := nexusChain.FundUsersWithToken(user.GetAddress(cardanofw.ChainIDNexus), cardanofw.DfmToWei(big.NewInt(400_000_000)), cardanofw.NSTokenID)
		require.NoError(t, err)

		userPk, err := user.GetPrivateKey(cardanofw.ChainIDNexus)
		require.NoError(t, err)

		fee := apex.GetMinBridgingFee(cardanofw.ChainIDNexus, true)
		opFee := nexusConfig.MinOperationFee
		totalFee := new(big.Int).Add(fee, opFee)
		sendAmountPerUser := cardanofw.ApexToWei(big.NewInt(1))
		totalSendAmount := new(big.Int).Mul(sendAmountPerUser, big.NewInt(2))

		t.Run("9.1 sendtx should fail", func(t *testing.T) {
			_, err = nexusChain.BridgingRequest(cardanofw.BridgingRequestParams{
				Ctx:            ctx,
				DestChainID:    cardanofw.ChainIDSolana,
				PrivateKey:     userPk,
				ChainIDsConfig: apex.GetChainIDsConfig(),
				Receivers: map[string]cardanofw.ReceiverAmount{
					apex.Users[0].GetAddress(cardanofw.ChainIDSolana): {
						TokenID: cardanofw.AP3XTokenID,
						Amount:  sendAmountPerUser,
					},
					apex.Users[1].GetAddress(cardanofw.ChainIDSolana): {
						TokenID: cardanofw.AP3XTokenID,
						Amount:  sendAmountPerUser,
					},
				},
				FeeAmount:      fee,
				OperationFee:   opFee,
				IsCurrencySrc:  true,
				IsCurrencyDest: false,
			})
			require.Error(t, err)
			require.ErrorContains(t, err, "solana destination chain does not support multiple receivers")
		})

		t.Run("9.2 currency to solana", func(t *testing.T) {
			beforeSendingAmount, err := apex.GetBalance(ctx, user, cardanofw.ChainIDNexus)
			require.NoError(t, err)

			tokenInfo, err := apex.GetBridgingTokensInfo(cardanofw.ChainIDNexus, cardanofw.ChainIDSolana, cardanofw.AP3XTokenID)
			require.NoError(t, err)

			txHash, err := nexusChain.DirectBridgingRequest(
				cardanofw.ChainIDToInt(cardanofw.ChainIDSolana),
				userPk,
				map[string]cardanofw.ReceiverAmount{
					apex.Users[0].GetAddress(cardanofw.ChainIDSolana): {
						TokenID: cardanofw.AP3XTokenID,
						Amount:  sendAmountPerUser,
					},
					apex.Users[1].GetAddress(cardanofw.ChainIDSolana): {
						TokenID: cardanofw.AP3XTokenID,
						Amount:  sendAmountPerUser,
					},
				},
				fee,
				opFee,
				tokenInfo.SrcTokenName,
			)
			require.NoError(t, err)

			fmt.Printf("Tx sent. hash: %s\n", txHash)

			lowerBoundary := new(big.Int).Sub(beforeSendingAmount[cardanowallet.AdaTokenName], new(big.Int).Add(totalSendAmount, totalFee))

			err = apex.WaitForAmountInRange(ctx, user, cardanofw.ChainIDNexus, lowerBoundary, beforeSendingAmount[cardanowallet.AdaTokenName],
				50, time.Second*30, tokenInfo.SrcTokenName)
			require.NoError(t, err)
		})

		t.Run("9.3 token to solana", func(t *testing.T) {
			tokenInfo, err := apex.GetBridgingTokensInfo(cardanofw.ChainIDNexus, cardanofw.ChainIDSolana, cardanofw.NSTokenID)
			require.NoError(t, err)

			err = executeInvalidNexusBridgingRequest(t, ctx, apex, user, InvalidNexusBridgingRequest{
				dstChainID: cardanofw.ChainIDToInt(cardanofw.ChainIDSolana),
				sender:     user,
				receivers: map[string]cardanofw.ReceiverAmount{
					apex.Users[0].GetAddress(cardanofw.ChainIDSolana): {
						TokenID: cardanofw.NSTokenID,
						Amount:  sendAmountPerUser,
					},
					apex.Users[1].GetAddress(cardanofw.ChainIDSolana): {
						TokenID: cardanofw.NSTokenID,
						Amount:  sendAmountPerUser,
					},
				},
				operationFee: opFee,
				tokenInfo:    tokenInfo,
			})
			require.NoError(t, err)
		})
	})

	t.Run("10. refund - more than one receiver from cardano chain", func(t *testing.T) {
		vectorChain := apex.GetChainMust(t, cardanofw.ChainIDVector).(*cardanofw.TestCardanoChain)
		userPk, err := user.GetPrivateKey(cardanofw.ChainIDVector)
		require.NoError(t, err)

		fee := apex.GetMinBridgingFee(cardanofw.ChainIDVector, false)
		opFee := cardanofw.DfmToWei(new(big.Int).SetUint64(vectorConfig.MinOperationFee))
		totalFee := new(big.Int).Add(fee, opFee)
		sendAmountPerUser := cardanofw.ApexToWei(big.NewInt(1))
		totalSendAmount := new(big.Int).Mul(sendAmountPerUser, big.NewInt(2))

		t.Run("10.1 sendtx should fail", func(t *testing.T) {
			_, err = vectorChain.BridgingRequest(cardanofw.BridgingRequestParams{
				Ctx:            ctx,
				DestChainID:    cardanofw.ChainIDSolana,
				PrivateKey:     userPk,
				ChainIDsConfig: apex.GetChainIDsConfig(),
				Receivers: map[string]cardanofw.ReceiverAmount{
					apex.Users[0].GetAddress(cardanofw.ChainIDSolana): {
						TokenID: cardanofw.AP3XTokenID,
						Amount:  sendAmountPerUser,
					},
					apex.Users[1].GetAddress(cardanofw.ChainIDSolana): {
						TokenID: cardanofw.AP3XTokenID,
						Amount:  sendAmountPerUser,
					},
				},
				FeeAmount:      fee,
				OperationFee:   opFee,
				IsCurrencySrc:  false,
				IsCurrencyDest: false,
			})
			require.Error(t, err)
			require.ErrorContains(t, err, "solana type chain does not support multiple receivers")
		})

		t.Run("10.2 currency to solana", func(t *testing.T) {
			beforeSendingAmount, err := apex.GetBalance(ctx, user, cardanofw.ChainIDVector)
			require.NoError(t, err)

			txHash, err := vectorChain.DirectBridgingRequest(
				cardanofw.BridgingRequestParams{
					Ctx:            ctx,
					DestChainID:    cardanofw.ChainIDSolana,
					PrivateKey:     userPk,
					ChainIDsConfig: apex.GetChainIDsConfig(),
					Receivers: map[string]cardanofw.ReceiverAmount{
						apex.Users[0].GetAddress(cardanofw.ChainIDSolana): {
							TokenID: cardanofw.AP3XTokenID,
							Amount:  sendAmountPerUser,
						},
						apex.Users[1].GetAddress(cardanofw.ChainIDSolana): {
							TokenID: cardanofw.AP3XTokenID,
							Amount:  sendAmountPerUser,
						},
					},
					FeeAmount:      fee,
					OperationFee:   opFee,
					IsCurrencySrc:  false,
					IsCurrencyDest: false,
				})
			require.NoError(t, err)

			fmt.Printf("Tx sent. hash: %s\n", txHash)

			tokensInfo, err := apex.GetBridgingTokensInfo(cardanofw.ChainIDVector, cardanofw.ChainIDSolana, cardanofw.AP3XTokenID)
			require.NoError(t, err)

			lowerBoundary := new(big.Int).Sub(beforeSendingAmount[cardanowallet.AdaTokenName], new(big.Int).Add(totalSendAmount, totalFee))

			err = apex.WaitForAmountInRange(ctx, user, cardanofw.ChainIDVector, lowerBoundary, beforeSendingAmount[cardanowallet.AdaTokenName],
				50, time.Second*30, tokensInfo.SrcTokenName)
			require.NoError(t, err)
		})

		t.Run("10.3 token to solana", func(t *testing.T) {
			_, err := cardanofw.FundUserWithToken(ctx, apex, cardanofw.ChainIDVector,
				apex.VectorInfo.GenesisWallet, apex.Users[0], cardanofw.VSTokenName,
				cardanofw.ApexToWei(big.NewInt(500_000_000)), cardanofw.ApexToWei(big.NewInt(1)), cardanofw.ApexToWei(big.NewInt(500_000_000)))
			require.NoError(t, err)

			tokensInfo, err := apex.GetBridgingTokensInfo(cardanofw.ChainIDVector, cardanofw.ChainIDSolana, cardanofw.VSTokenID)
			require.NoError(t, err)

			beforeSendingAmount, err := apex.GetBalanceWithTokenName(ctx, user, cardanofw.ChainIDVector, tokensInfo.SrcTokenName)
			require.NoError(t, err)

			txHash, err := vectorChain.DirectBridgingRequest(
				cardanofw.BridgingRequestParams{
					Ctx:            ctx,
					DestChainID:    cardanofw.ChainIDSolana,
					PrivateKey:     userPk,
					ChainIDsConfig: apex.GetChainIDsConfig(),
					Receivers: map[string]cardanofw.ReceiverAmount{
						apex.Users[0].GetAddress(cardanofw.ChainIDSolana): {
							TokenID: cardanofw.VSTokenID,
							Amount:  sendAmountPerUser,
						},
						apex.Users[1].GetAddress(cardanofw.ChainIDSolana): {
							TokenID: cardanofw.VSTokenID,
							Amount:  sendAmountPerUser,
						},
					},
					FeeAmount:      fee,
					OperationFee:   opFee,
					IsCurrencySrc:  false,
					IsCurrencyDest: false,
				})
			require.NoError(t, err)

			fmt.Printf("Tx sent. hash: %s\n", txHash)

			err = apex.WaitForExactAmount(ctx, user, cardanofw.ChainIDVector, beforeSendingAmount[tokensInfo.SrcTokenName],
				50, time.Second*30, tokensInfo.SrcTokenName)
			require.NoError(t, err)
		})
	})
}

func Test_SkylineSolana_SecurityTesting(t *testing.T) {
	const (
		apiKey           = "test_api_key"
		maxWaitTimeSec   = 600
		retryIntervalSec = 10
	)

	ctx, cncl := context.WithCancel(context.Background())
	defer cncl()

	primeConfig, cardanoConfig := cardanofw.NewPrimeChainConfig(), cardanofw.NewCardanoChainConfig(true)
	vectorConfig := cardanofw.NewVectorChainConfig(map[uint16]string{
		cardanofw.ASOLTokenID: cardanofw.ASOLTokenName,
		cardanofw.USDTTokenID: cardanofw.USDTTokenName,
	})
	nexusConfig := cardanofw.NewNexusChainConfig(true)

	solanaConfig := cardanofw.NewSolanaChainConfig(true)

	apex := cardanofw.SetupAndRunSkylineBridge(
		t, ctx,
		cardanofw.WithAPIKey(apiKey),
		cardanofw.WithCardanoConfig(cardanoConfig),
		cardanofw.WithPrimeConfig(primeConfig),
		cardanofw.WithVectorConfig(vectorConfig),
		cardanofw.WithSolanaConfig(solanaConfig),
		cardanofw.WithNexusConfig(nexusConfig),
		cardanofw.WithUserCnt(2),
	)

	defer require.True(t, apex.ApexBridgeProcessesRunning())

	user := apex.Users[0]

	solanaChain := apex.GetChainMust(t, cardanofw.ChainIDSolana).(*cardanofw.TestSolanaChain)

	// A failed transaction keeps the inner instructions executed before the failure, so a bridge_request
	// followed by an always failing instruction leaves the emit_cpi! BridgeRequestEvent in its metadata
	// while nothing is locked on Solana.
	// The bridge must ignore such a transaction and not release funds on the destination chain.
	t.Run("failed tx with bridging event", func(t *testing.T) {
		tokensInfo, err := apex.GetBridgingTokensInfo(cardanofw.ChainIDSolana, cardanofw.ChainIDVector, cardanofw.WSOLTokenID)
		require.NoError(t, err)

		// different amounts, so the destination balance tells which of the requests were paid out
		failedTxAmount := cardanofw.SolanaToWei(big.NewInt(3))
		validTxAmount := cardanofw.SolanaToWei(big.NewInt(1))

		srcBalance, err := apex.GetBalanceWithTokenName(ctx, user, cardanofw.ChainIDSolana, tokensInfo.SrcTokenName)
		require.NoError(t, err)

		dstBalance, err := apex.GetBalanceWithTokenName(ctx, user, cardanofw.ChainIDVector, tokensInfo.DstTokenName)
		require.NoError(t, err)

		prevDstAmount := cardanofw.SetOrDefault(dstBalance[tokensInfo.DstTokenName], big.NewInt(0))

		bridgingRequestParams := func(amount *big.Int) cardanofw.BridgingRequestParams {
			return cardanofw.BridgingRequestParams{
				Ctx:         ctx,
				DestChainID: cardanofw.ChainIDVector,
				PrivateKey:  user.SolanaWallet.PrivateKey.String(),
				Receivers: map[string]cardanofw.ReceiverAmount{
					user.GetAddress(cardanofw.ChainIDVector): {
						TokenID: cardanofw.WSOLTokenID,
						Amount:  amount,
					},
				},
				FeeAmount:    solanaConfig.MinBridgingFee,
				OperationFee: solanaConfig.MinOperationFee,
			}
		}

		failedTxSig, err := solanaChain.BridgingRequestWithFailingInstruction(bridgingRequestParams(failedTxAmount))
		require.NoError(t, err)

		fmt.Printf("failed tx with bridging event finalized. sig: %s\n", failedTxSig)

		// the transaction reverted, so nothing was locked on solana
		srcBalanceAfter, err := apex.GetBalanceWithTokenName(ctx, user, cardanofw.ChainIDSolana, tokensInfo.SrcTokenName)
		require.NoError(t, err)
		require.Equal(t, srcBalance[tokensInfo.SrcTokenName], srcBalanceAfter[tokensInfo.SrcTokenName])

		// the tracker processes transactions in order, so once a later valid request
		// is executed the failed transaction has been processed (or skipped) as well
		validTxSig, err := solanaChain.BridgingRequest(bridgingRequestParams(validTxAmount))
		require.NoError(t, err)

		state, err := cardanofw.WaitForRequestStates(ctx, apex, cardanofw.ChainIDSolana, validTxSig, apiKey,
			[]string{cardanofw.BatchStateExecuted}, maxWaitTimeSec)
		require.NoError(t, err)
		require.Equal(t, cardanofw.BatchStateExecuted, state)

		apiURL, err := apex.GetBridgingAPI()
		require.NoError(t, err)

		failedTxState, err := cardanofw.GetBridgingRequestState(ctx, fmt.Sprintf(
			"%s/api/BridgingRequestState/Get?chainId=%s&txHash=%s", apiURL, cardanofw.ChainIDSolana, failedTxSig), apiKey)
		if err == nil {
			require.Failf(t, "failed transaction was accepted as a bridging request",
				"sig: %s, state: %s", failedTxSig, failedTxState.Status)
		}

		require.ErrorContains(t, err, fmt.Sprintf("%d", http.StatusNotFound))

		err = apex.WaitForExactAmount(ctx, user, cardanofw.ChainIDVector, new(big.Int).Add(prevDstAmount, validTxAmount),
			maxWaitTimeSec/retryIntervalSec, time.Second*retryIntervalSec, tokensInfo.DstTokenName)
		require.NoError(t, err)
	})

	// The event tracker attributes every "Program data:" log line in a transaction to the tracked skyline
	// program as long as the transaction contains a top-level skyline instruction - it never checks which
	// program actually emitted the line. An attacker can therefore deploy their own program that emits a
	// forged BridgeRequestEvent, put it in a transaction next to a genuine (dust) skyline bridge_request,
	// and have the bridge release the forged amount on the destination chain with nothing locked for it.
	// The transaction succeeds on chain, so this is not covered by the failed-transaction check above.
	t.Run("forged bridge event via unrelated program", func(t *testing.T) {
		attacker := apex.Users[0]
		throwaway := apex.Users[1]

		tokensInfo, err := apex.GetBridgingTokensInfo(cardanofw.ChainIDSolana, cardanofw.ChainIDVector, cardanofw.WSOLTokenID)
		require.NoError(t, err)

		// the forged amount is far larger than anything locked, so the destination balance tells the result
		forgedAmount := cardanofw.SolanaToWei(big.NewInt(2))
		controlAmount := cardanofw.SolanaToWei(big.NewInt(1))
		dustAmount := cardanofw.LamportToWei(solanaConfig.MinBridgingAmount)

		// the attacker deploys and owns the program that will emit the forged event
		maliciousProgramID, err := solanaChain.DeployMaliciousLoggerProgram(ctx, attacker.SolanaWallet.PrivateKey.String())
		require.NoError(t, err)

		fmt.Printf("malicious logger program deployed by attacker: %s\n", maliciousProgramID)

		attackerSrcBefore, err := apex.GetBalanceWithTokenName(ctx, attacker, cardanofw.ChainIDSolana, tokensInfo.SrcTokenName)
		require.NoError(t, err)

		attackerDstBalance, err := apex.GetBalanceWithTokenName(ctx, attacker, cardanofw.ChainIDVector, tokensInfo.DstTokenName)
		require.NoError(t, err)

		attackerDstPrev := cardanofw.SetOrDefault(attackerDstBalance[tokensInfo.DstTokenName], big.NewInt(0))

		// a BridgeRequestEvent crediting the attacker a large amount, backed by no locked tokens
		forgedEvent := skyline_program.BridgeRequestEvent{
			Sender:           attacker.SolanaWallet.PublicKey,
			Amount:           cardanofw.WeiToLamport(forgedAmount).Uint64(),
			Receiver:         attacker.GetAddress(cardanofw.ChainIDVector),
			DestinationChain: cardanofw.ChainIDVector,
			MintToken:        solana.MustPublicKeyFromBase58(cardanofw.WSOLMintAddress),
			BridgeFee:        solanaConfig.MinBridgingFee.Uint64(),
			OperationFee:     solanaConfig.MinOperationFee.Uint64(),
			Value:            cardanofw.WeiToLamport(forgedAmount).Uint64() + solanaConfig.MinBridgingFee.Uint64(),
		}

		forgedEventData, err := cardanofw.ForgeBridgeRequestEvent(forgedEvent)
		require.NoError(t, err)

		// the genuine top-level skyline instruction locks only dust, and to a throwaway address so it does
		// not change the attacker's destination balance
		realParams := cardanofw.BridgingRequestParams{
			Ctx:         ctx,
			DestChainID: cardanofw.ChainIDVector,
			PrivateKey:  attacker.SolanaWallet.PrivateKey.String(),
			Receivers: map[string]cardanofw.ReceiverAmount{
				throwaway.GetAddress(cardanofw.ChainIDVector): {
					TokenID: cardanofw.WSOLTokenID,
					Amount:  dustAmount,
				},
			},
			FeeAmount:    solanaConfig.MinBridgingFee,
			OperationFee: solanaConfig.MinOperationFee,
		}

		forgedSig, err := solanaChain.SendForgedBridgeRequest(realParams, maliciousProgramID, forgedEventData)
		require.NoError(t, err)

		fmt.Printf("forged-event tx finalized. sig: %s\n", forgedSig)

		// the skyline program locked only dust for the forged event's sender, far less than the forged amount
		attackerSrcAfter, err := apex.GetBalanceWithTokenName(ctx, attacker, cardanofw.ChainIDSolana, tokensInfo.SrcTokenName)
		require.NoError(t, err)

		locked := new(big.Int).Sub(attackerSrcBefore[tokensInfo.SrcTokenName], attackerSrcAfter[tokensInfo.SrcTokenName])
		require.Truef(t, locked.Cmp(forgedAmount) < 0,
			"attacker locked %s which is not less than the forged amount %s", locked, forgedAmount)

		// watermark: a later valid request; the tracker processes transactions in order, so once this one
		// is executed the forged transaction has been processed (or rejected) as well
		controlParams := cardanofw.BridgingRequestParams{
			Ctx:         ctx,
			DestChainID: cardanofw.ChainIDVector,
			PrivateKey:  attacker.SolanaWallet.PrivateKey.String(),
			Receivers: map[string]cardanofw.ReceiverAmount{
				attacker.GetAddress(cardanofw.ChainIDVector): {
					TokenID: cardanofw.WSOLTokenID,
					Amount:  controlAmount,
				},
			},
			FeeAmount:    solanaConfig.MinBridgingFee,
			OperationFee: solanaConfig.MinOperationFee,
		}

		controlSig, err := solanaChain.BridgingRequest(controlParams)
		require.NoError(t, err)

		state, err := cardanofw.WaitForRequestStates(ctx, apex, cardanofw.ChainIDSolana, controlSig, apiKey,
			[]string{cardanofw.BatchStateExecuted}, maxWaitTimeSec)
		require.NoError(t, err)
		require.Equal(t, cardanofw.BatchStateExecuted, state)

		// secure behaviour: the attacker received only the control amount, not the forged amount. On the
		// vulnerable tracker the balance also includes the forged amount and this overshoots, failing the test.
		err = apex.WaitForExactAmount(ctx, attacker, cardanofw.ChainIDVector, new(big.Int).Add(attackerDstPrev, controlAmount),
			maxWaitTimeSec/retryIntervalSec, time.Second*retryIntervalSec, tokensInfo.DstTokenName)
		require.NoError(t, err)
	})

	t.Run("off-curve solana receiver", func(t *testing.T) {
		nexusChain := apex.GetChainMust(t, cardanofw.ChainIDNexus).(*cardanofw.TestEVMChain)

		err := nexusChain.FundUsersWithToken(user.GetAddress(cardanofw.ChainIDNexus), cardanofw.DfmToWei(big.NewInt(400_000_000)), cardanofw.NSTokenID)
		require.NoError(t, err)

		pda, _, err := solana.FindProgramAddress([][]byte{[]byte("off-curve-receiver")}, solana.SystemProgramID)
		require.NoError(t, err)
		require.False(t, pda.IsOnCurve())

		tokensInfo, err := apex.GetBridgingTokensInfo(cardanofw.ChainIDNexus, cardanofw.ChainIDSolana, cardanofw.NSTokenID)
		require.NoError(t, err)

		t.Run("request is refunded", func(t *testing.T) {
			err := executeInvalidNexusBridgingRequest(t, ctx, apex, user, InvalidNexusBridgingRequest{
				dstChainID: cardanofw.ChainIDToInt(cardanofw.ChainIDSolana),
				sender:     user,
				receivers: map[string]cardanofw.ReceiverAmount{
					pda.String(): {
						TokenID: cardanofw.NSTokenID,
						Amount:  cardanofw.ApexToWei(big.NewInt(1)),
					},
				},
				operationFee: nexusConfig.MinOperationFee,
				tokenInfo:    tokensInfo,
			})
			require.NoError(t, err)
		})

		t.Run("solana bridging still works", func(t *testing.T) {
			e2ehelper.ExecuteSingleBridging(
				t, ctx, apex, user, user, cardanofw.ChainIDNexus, cardanofw.ChainIDSolana, cardanofw.ApexToWei(big.NewInt(1)),
				cardanofw.NSTokenID, true)
		})
	})
}

func waitForInvalidTestResultSol(
	t *testing.T, ctx context.Context, apex *cardanofw.ApexSystem, srcChainID cardanofw.ChainID,
	tokensInfo *cardanofw.BridgingTokensInfo, user *cardanofw.TestApexUser,
	txHash string, beforeSendingAmount map[string]*big.Int,
	refundEnabled bool, maxWaitTimeSec, retryIntervalSec uint,
) {
	t.Helper()

	retryIntervalSec = max(retryIntervalSec, 1)
	numRetries := max(1, int(maxWaitTimeSec/retryIntervalSec))

	if refundEnabled {
		fmt.Printf("Tx sent. hash: %s, beforeSendingAmount: %+v\n", txHash,
			beforeSendingAmount)

		err := apex.WaitForExactAmount(ctx, user, srcChainID, beforeSendingAmount[tokensInfo.SrcTokenName],
			numRetries, time.Second*time.Duration(retryIntervalSec), tokensInfo.SrcTokenName)
		require.NoError(t, err)
	} else {
		cardanofw.WaitForInvalidState(t, ctx, apex, srcChainID, txHash, apex.Config.APIKey, maxWaitTimeSec)
	}
}
