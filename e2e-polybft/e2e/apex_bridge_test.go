package e2e

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/big"
	"math/rand"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/0xPolygon/polygon-edge/consensus/polybft/contractsapi"
	"github.com/0xPolygon/polygon-edge/contracts"
	"github.com/0xPolygon/polygon-edge/crypto"
	"github.com/0xPolygon/polygon-edge/e2e-polybft/cardanofw"
	"github.com/0xPolygon/polygon-edge/e2e-polybft/e2ehelper"
	"github.com/0xPolygon/polygon-edge/e2e-polybft/framework"
	"github.com/0xPolygon/polygon-edge/helper/common"
	"github.com/0xPolygon/polygon-edge/txrelayer"
	"github.com/0xPolygon/polygon-edge/types"
	infracommon "github.com/Ethernal-Tech/cardano-infrastructure/common"
	"github.com/Ethernal-Tech/cardano-infrastructure/sendtx"
	infrawallet "github.com/Ethernal-Tech/cardano-infrastructure/wallet"
	"github.com/Ethernal-Tech/ethgo"
	"github.com/Ethernal-Tech/ethgo/abi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	urlFlag = "--url"
	keyFlag = "--key"
	dirFlag = "--dir"
)

var (
	gatewayVersionMethod              = abi.MustNewMethod("function version() view returns (string)")
	gatewayNativeTokenPredicateMethod = abi.MustNewMethod("function nativeTokenPredicate() view returns (address)")
	gatewayValidatorsMethod           = abi.MustNewMethod("function validators() view returns (address)")
)

// Download Cardano executables from https://github.com/IntersectMBO/cardano-node/releases/tag/8.7.3 and unpack tar.gz file
// Add directory where unpacked files are located to the $PATH (in example bellow `~/Apps/cardano`)
// eq add line `export PATH=$PATH:~/Apps/cardano` to  `~/.bashrc`
// cd e2e-polybft/e2e
// ONLY_RUN_APEX_BRIDGE=true go test -v -timeout 0 -run ^Test_OnlyRunApexBridge_WithNexusAndVector$ github.com/0xPolygon/polygon-edge/e2e-polybft/e2e
func Test_OnlyRunApexBridge_WithNexusAndVector(t *testing.T) {
	if !cardanofw.IsEnvVarTrue("ONLY_RUN_APEX_BRIDGE") {
		t.Skip()
	}

	const (
		apiKey = "test_api_key"
	)

	ctx, cncl := context.WithCancel(context.Background())
	defer cncl()

	apex := cardanofw.SetupAndRunApexBridge(
		t, ctx,
		cardanofw.WithAPIKey(apiKey),
		cardanofw.WithVectorEnabled(true),
		cardanofw.WithNexusEnabled(true),
		cardanofw.WithTelemetryConfig(cardanofw.PrometheusTelemetry),
		cardanofw.WithUserCnt(1),
	)

	defer require.True(t, apex.ApexBridgeProcessesRunning())

	oracleAPI, err := apex.GetBridgingAPI()
	require.NoError(t, err)

	fmt.Printf("oracle API: %s\n", oracleAPI)
	fmt.Printf("oracle API key: %s\n", apiKey)

	fmt.Printf("prime network url: %s\n", apex.PrimeInfo.NetworkAddress)
	fmt.Printf("prime ogmios url: %s\n", apex.PrimeInfo.OgmiosURL)
	fmt.Printf("prime bridging addr: %s\n", apex.PrimeInfo.MultisigAddr)
	fmt.Printf("prime fee addr: %s\n", apex.PrimeInfo.FeeAddr)
	fmt.Printf("prime socket path: %s\n", apex.PrimeInfo.SocketPath)

	fmt.Printf("vector network url: %s\n", apex.VectorInfo.NetworkAddress)
	fmt.Printf("vector ogmios url: %s\n", apex.VectorInfo.OgmiosURL)
	fmt.Printf("vector bridging addr: %s\n", apex.VectorInfo.MultisigAddr)
	fmt.Printf("vector fee addr: %s\n", apex.VectorInfo.FeeAddr)
	fmt.Printf("vector socket path: %s\n", apex.VectorInfo.SocketPath)

	user := apex.Users[0]
	userPrimeSK, err := user.GetPrivateKey(cardanofw.ChainIDPrime)
	require.NoError(t, err)
	userVectorSK, err := user.GetPrivateKey(cardanofw.ChainIDVector)
	require.NoError(t, err)
	userNexusPK, err := user.GetPrivateKey(cardanofw.ChainIDNexus)
	require.NoError(t, err)

	nexusAdminKeyRaw, err := apex.NexusInfo.AdminKey.MarshallPrivateKey()
	require.NoError(t, err)

	fmt.Printf("user prime addr: %s\n", user.GetAddress(cardanofw.ChainIDPrime))
	fmt.Printf("user prime signing key hex: %s\n", userPrimeSK)
	fmt.Printf("user vector addr: %s\n", user.GetAddress(cardanofw.ChainIDVector))
	fmt.Printf("user vector signing key hex: %s\n", userVectorSK)

	jsonRPCClient, err := cardanofw.JSONRPCClient(apex.NexusInfo.JSONRPCAddr)
	require.NoError(t, err)

	nexusChainID, err := jsonRPCClient.ChainID()
	require.NoError(t, err)

	fmt.Printf("nexus user addr: %s\n", user.GetAddress(cardanofw.ChainIDNexus))
	fmt.Printf("nexus user signing key: %s\n", userNexusPK)
	fmt.Printf("nexus url: %s\n", apex.NexusInfo.JSONRPCAddr)
	fmt.Printf("nexus gateway sc addr: %s\n", apex.NexusInfo.GatewayAddress)
	fmt.Printf("nexus chainID: %v\n", nexusChainID)
	fmt.Printf("nexus admin key: %v\n", hex.EncodeToString(nexusAdminKeyRaw))

	proxyAdminPrivateKeyRaw, err := apex.GetBridgeProxyAdmin().MarshallPrivateKey()
	require.NoError(t, err)

	privateKeyRaw, err := apex.GetBridgeAdmin().MarshallPrivateKey()
	require.NoError(t, err)

	fmt.Printf("bridge url: %s\n", apex.GetBridgeDefaultJSONRPCAddr())
	fmt.Printf("bridge admin key: %s\n", hex.EncodeToString(privateKeyRaw))
	fmt.Printf("bridge admin address: %s\n", apex.GetBridgeAdmin().Address())
	fmt.Printf("bridge proxy admin key: %s\n", hex.EncodeToString(proxyAdminPrivateKeyRaw))
	fmt.Printf("bridge proxy admin address: %s\n", apex.GetBridgeProxyAdmin().Address())

	for i := 0; i < apex.GetValidatorsCount(); i++ {
		fmt.Printf("validator %d `--telemetry` flag telemetry url(s): %s\n",
			i+1, apex.Config.GetTelemetryForValidatorIdx(i))
	}

	signalChannel := make(chan os.Signal, 1)
	// Notify the signalChannel when the interrupt signal is received (Ctrl+C)
	signal.Notify(signalChannel, os.Interrupt, syscall.SIGTERM)

	<-signalChannel
}

func TestE2E_ApexBridge_UpdateApexBridgeSmartContract(t *testing.T) {
	if cardanofw.ShouldSkipE2RRedundantTests() {
		t.Skip()
	}

	currentWorkingDir, err := os.Getwd()
	require.NoError(t, err)

	ctx, cncl := context.WithCancel(context.Background())
	defer cncl()

	apex := cardanofw.SetupAndRunApexBridge(
		t, ctx,
		cardanofw.WithAPIValidatorID(-2),
	)

	defer require.True(t, apex.ApexBridgeProcessesRunning())

	txRelayer, err := txrelayer.NewTxRelayer(txrelayer.WithClient(apex.BridgeCluster.Servers[0].JSONRPC()))
	require.NoError(t, err)

	privateKeyRaw, err := apex.GetBridgeProxyAdmin().MarshallPrivateKey()
	require.NoError(t, err)

	tmpPath, err := os.MkdirTemp("", "TestE2E_ApexBridge_UpdateApexBridgeSmartContract")
	require.NoError(t, err)

	defer os.RemoveAll(tmpPath)

	baseRepoFilePath := filepath.Join(tmpPath, "apex-bridge-smartcontracts")
	bridgeSolFilePath := filepath.Join(baseRepoFilePath, "contracts", "Bridge.sol")

	getVersion := func(t *testing.T) string {
		t.Helper()

		fn := contractsapi.ApexBridgeContracts.Bridge.Abi.GetMethod("version")

		fncall, err := fn.Encode([]any{})
		require.NoError(t, err)

		response, err := txRelayer.Call(types.ZeroAddress, contracts.Bridge, fncall)
		require.NoError(t, err)

		byteResponse, err := hex.DecodeString(strings.TrimPrefix(response, "0x"))
		require.NoError(t, err)

		decoded, err := fn.Outputs.Decode(byteResponse)
		require.NoError(t, err)

		mp, _ := decoded.(map[string]any)

		return mp["0"].(string)
	}

	var (
		stdOutBuffer   bytes.Buffer
		desiredVersion = "190843934374.0323.2371283182"
		oldVersion     = getVersion(t)
	)

	require.NoError(t, cardanofw.RunCommand("git", []string{"submodule"}, &stdOutBuffer))
	fmt.Printf("git submodule output:\n%s\n", stdOutBuffer.String())

	re := regexp.MustCompile(`(?m)[- ]?([a-f0-9]{40})\s+(?:\./|\.\./)*` + regexp.QuoteMeta("apex-bridge-smartcontracts") + `(?:\s+\(.*\))?`)

	match := re.FindStringSubmatch(stdOutBuffer.String())
	require.Greater(t, len(match), 1)

	branchName := match[1]
	require.Greater(t, len(branchName), 0)

	fmt.Printf("apex-bridge-smartcontracts branchName: %s\n", branchName)

	// first upgrade just to clone repository
	require.NoError(t, cardanofw.RunCommand(cardanofw.ResolveApexBridgeBinary(), []string{
		"deploy-evm", "upgrade",
		urlFlag, apex.GetBridgeDefaultJSONRPCAddr(),
		keyFlag, hex.EncodeToString(privateKeyRaw),
		dirFlag, tmpPath,
		"--clone",
		"--branch", branchName,
		"--repo", "https://github.com/Ethernal-Tech/apex-bridge-smartcontracts",
		"--contract", "Bridge:" + contracts.Bridge.String(),
	}, os.Stdout))

	content, err := os.ReadFile(bridgeSolFilePath)
	require.NoError(t, err)

	// Regular expression to match the version function and its return string
	// This pattern matches the function declaration and captures the string to replace
	pattern := `(function version\(\) public pure returns \(string memory\)\s*\{\s*return ")([^"]+)(";)`
	re = regexp.MustCompile(pattern)

	// Replace the string
	replacePattern := fmt.Sprintf("${1}%s${3}", desiredVersion)
	newContent := re.ReplaceAll(content, []byte(replacePattern))

	require.NoError(t, os.WriteFile(bridgeSolFilePath, newContent, 0660))

	require.NoError(t, os.Chdir(baseRepoFilePath))
	// must compile hardhat script(s) again
	require.NoError(t, cardanofw.RunCommand("npx", []string{"hardhat", "compile"}, os.Stdout))
	require.NoError(t, os.Chdir(currentWorkingDir))

	// second upgrade upgrades changed contract
	require.NoError(t, cardanofw.RunCommand(cardanofw.ResolveApexBridgeBinary(), []string{
		"deploy-evm", "upgrade",
		urlFlag, apex.GetBridgeDefaultJSONRPCAddr(),
		keyFlag, hex.EncodeToString(privateKeyRaw),
		dirFlag, tmpPath,
		"--contract", "Bridge:" + contracts.Bridge.String(),
	}, os.Stdout))

	newVersion := getVersion(t)

	require.NotEqual(t, oldVersion, newVersion)
	require.Equal(t, desiredVersion, newVersion)

	// send bridging tx should work after upgrading
	e2ehelper.ExecuteSingleBridging(
		t, ctx, apex, apex.Users[0], apex.Users[0], cardanofw.ChainIDPrime, cardanofw.ChainIDVector, cardanofw.ApexToDfm(big.NewInt(1)))
}

func TestE2E_ApexBridge_EVMGatewayUpgrade(t *testing.T) {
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

	txRelayer, err := txrelayer.NewTxRelayer(txrelayer.WithClient(nexusRPC))
	require.NoError(t, err)

	call := func(t *testing.T, contract types.Address, fn *abi.Method) any {
		t.Helper()

		fncall, err := fn.Encode([]any{})
		require.NoError(t, err)

		response, err := txRelayer.Call(types.ZeroAddress, contract, fncall)
		require.NoError(t, err)

		byteResponse, err := hex.DecodeString(strings.TrimPrefix(response, "0x"))
		require.NoError(t, err)

		decoded, err := fn.Outputs.Decode(byteResponse)
		require.NoError(t, err)

		mp, _ := decoded.(map[string]any)

		return mp["0"]
	}

	getAddress := func(t *testing.T, contract types.Address, fn *abi.Method) types.Address {
		t.Helper()

		addr, ok := call(t, contract, fn).(ethgo.Address)
		require.True(t, ok)

		return types.Address(addr)
	}

	getVersion := func(t *testing.T, contract types.Address) string {
		t.Helper()

		version, ok := call(t, contract, gatewayVersionMethod).(string)
		require.True(t, ok)

		return version
	}

	gateway := apex.NexusInfo.GatewayAddress
	proxies := map[string]types.Address{
		"Gateway":              gateway,
		"NativeTokenPredicate": getAddress(t, gateway, gatewayNativeTokenPredicateMethod),
		"Validators":           getAddress(t, gateway, gatewayValidatorsMethod),
	}

	const desiredVersion = "190843934374.0323.2371283182"

	contracts := make([]string, 0, len(proxies))
	oldVersions := make(map[string]string, len(proxies))

	for name, proxy := range proxies {
		contracts = append(contracts, name+":"+proxy.String())
		oldVersions[name] = getVersion(t, proxy)
	}

	tmpPath, err := os.MkdirTemp("", "TestE2E_ApexBridge_EVMGatewayUpgrade")
	require.NoError(t, err)

	defer os.RemoveAll(tmpPath)

	baseRepoFilePath := filepath.Join(tmpPath, "apex-evm-gateway")

	// first upgrade just to clone repository
	require.NoError(t, nexusChain.UpgradeGatewayContracts(tmpPath, true, contracts...))

	// Regular expression to match the version function and its return string
	re := regexp.MustCompile(`(function version\(\) public pure returns \(string memory\)\s*\{\s*return ")([^"]+)(";)`)

	for name := range proxies {
		solFilePath := filepath.Join(baseRepoFilePath, "contracts", name+".sol")

		content, err := os.ReadFile(solFilePath)
		require.NoError(t, err)

		newContent := re.ReplaceAll(content, []byte(fmt.Sprintf("${1}%s${3}", desiredVersion)))
		require.NotEqual(t, content, newContent, "version() not found in %s", solFilePath)

		require.NoError(t, os.WriteFile(solFilePath, newContent, 0660))
	}

	compileCmd := exec.Command("npx", "hardhat", "compile")
	compileCmd.Dir = baseRepoFilePath

	compileOutput, err := compileCmd.CombinedOutput()
	require.NoError(t, err, "hardhat compile failed: %s", compileOutput)

	// second upgrade upgrades changed contracts
	require.NoError(t, nexusChain.UpgradeGatewayContracts(
		filepath.Join(baseRepoFilePath, "artifacts"), false, contracts...))

	for name, proxy := range proxies {
		newVersion := getVersion(t, proxy)

		require.NotEqual(t, oldVersions[name], newVersion, name)
		require.Equal(t, desiredVersion, newVersion, name)
	}

	// bridging should work after upgrading: Nexus -> Vector goes through Gateway.withdraw,
	// Vector -> Nexus through a signed batch (Gateway.deposit, NativeTokenPredicate.deposit)
	sendAmountDfm := cardanofw.WeiToDfm(ethgo.Ether(1))

	e2ehelper.ExecuteSingleBridging(
		t, ctx, apex, user, user, cardanofw.ChainIDNexus, cardanofw.ChainIDVector, sendAmountDfm)

	e2ehelper.ExecuteSingleBridging(
		t, ctx, apex, user, user, cardanofw.ChainIDVector, cardanofw.ChainIDNexus, sendAmountDfm)
}

func TestE2E_ApexBridge_UpdateBladeSmartContract(t *testing.T) {
	if cardanofw.ShouldSkipE2RRedundantTests() {
		t.Skip()
	}

	bladeProxyAdmin, err := crypto.GenerateECDSAKey()
	require.NoError(t, err)

	cluster := framework.NewTestCluster(t, 10,
		framework.WithProxyContractsAdmin(bladeProxyAdmin.Address().String()))
	defer cluster.Stop()

	cluster.WaitForReady(t)

	txRelayer, err := txrelayer.NewTxRelayer(txrelayer.WithClient(cluster.Servers[0].JSONRPC()))
	require.NoError(t, err)

	privateKeyRaw, err := bladeProxyAdmin.MarshallPrivateKey()
	require.NoError(t, err)

	tmpPath, err := os.MkdirTemp("", "TestE2E_ApexBridge_UpdateBladeSmartContract")
	require.NoError(t, err)

	defer os.RemoveAll(tmpPath)

	bridgeSolFilePath := filepath.Join(tmpPath, "contracts", "blade", "staking", "StakeManager.sol")

	getVersion := func(t *testing.T) string {
		t.Helper()

		fn := contractsapi.StakeManager.Abi.GetMethod("version")

		fncall, err := fn.Encode([]any{})
		require.NoError(t, err)

		response, err := txRelayer.Call(types.ZeroAddress, contracts.StakeManagerContract, fncall)
		require.NoError(t, err)

		byteResponse, err := hex.DecodeString(strings.TrimPrefix(response, "0x"))
		require.NoError(t, err)

		decoded, err := fn.Outputs.Decode(byteResponse)
		require.NoError(t, err)

		mp, _ := decoded.(map[string]any)

		return mp["0"].(string)
	}

	var (
		stdOutBuffer   bytes.Buffer
		desiredVersion = "190843934374.0323.2371283182"
		oldVersion     = getVersion(t)
		bladeBinary    = framework.ResolveBladeBinary()
	)

	fmt.Println(oldVersion)

	require.NoError(t, cardanofw.RunCommand("git", []string{"submodule"}, &stdOutBuffer))
	fmt.Printf("git submodule output:\n%s\n", stdOutBuffer.String())

	re := regexp.MustCompile(`(?m)[- ]?([a-f0-9]{40})\s+(?:\./|\.\./)*` + regexp.QuoteMeta("blade-contracts") + `(?:\s+\(.*\))?`)

	match := re.FindStringSubmatch(stdOutBuffer.String())
	require.Greater(t, len(match), 1)

	branchName := match[1]

	require.Greater(t, len(branchName), 0, "blade-contracts branch not found")
	fmt.Printf("blade-contracts branchName: %s\n", branchName)

	// first upgrade just to clone repository
	require.NoError(t, cardanofw.RunCommand(bladeBinary, []string{
		"sc", "deploy",
		"--rpc-url", cluster.Servers[0].JSONRPCAddr(),
		"--private-key", hex.EncodeToString(privateKeyRaw),
		dirFlag, tmpPath,
		"--revision", branchName,
		"--source", "https://github.com/Ethernal-Tech/blade-contracts-apex-bridge",
		"--select", "SM->contracts/blade/staking/StakeManager.sol",
	}, os.Stdout))

	content, err := os.ReadFile(bridgeSolFilePath)
	require.NoError(t, err)

	// Regular expression to match the version function and its return string
	// This pattern matches the function declaration and captures the string to replace
	pattern := `(function version\(\) public pure returns \(string memory\)\s*\{\s*return ")([^"]+)(";)`
	re = regexp.MustCompile(pattern)

	// Replace the string
	replacePattern := fmt.Sprintf("${1}%s${3}", desiredVersion)
	newContent := re.ReplaceAll(content, []byte(replacePattern))

	require.NoError(t, os.WriteFile(bridgeSolFilePath, newContent, 0660))

	// second upgrade upgrades changed contract
	require.NoError(t, cardanofw.RunCommand(bladeBinary, []string{
		"sc", "deploy",
		"--rpc-url", cluster.Servers[0].JSONRPCAddr(),
		"--private-key", hex.EncodeToString(privateKeyRaw),
		"--source", tmpPath,
		"--compile",
		"--select", "SM->contracts/blade/staking/StakeManager.sol",
	}, os.Stdout))

	newVersion := getVersion(t)

	require.NotEqual(t, oldVersion, newVersion)
	require.Equal(t, desiredVersion, newVersion)
}

func TestE2E_ApexBridge_CardanoOracleState(t *testing.T) {
	if cardanofw.ShouldSkipE2RRedundantTests() {
		t.Skip()
	}

	const apiKey = "my_api_key"

	ctx, cncl := context.WithCancel(context.Background())
	defer cncl()

	apex := cardanofw.SetupAndRunApexBridge(
		t, ctx,
		cardanofw.WithAPIKey(apiKey),
		cardanofw.WithAPIValidatorID(-1),
	)

	defer require.True(t, apex.ApexBridgeProcessesRunning())

	apiURLs, err := apex.GetBridgingAPIs()
	require.NoError(t, err)

	require.Equal(t, apex.GetValidatorsCount(), len(apiURLs))

	ticker := time.NewTicker(time.Second * 4)
	defer ticker.Stop()

	goodOraclesCount := 0

	for goodOraclesCount < apex.GetValidatorsCount() {
		select {
		case <-ctx.Done():
			t.Fatal("timeout")
		case <-ticker.C:
		}

		goodOraclesCount = 0

	outerLoop:
		for _, apiURL := range apiURLs {
			for _, chainID := range []string{cardanofw.ChainIDVector, cardanofw.ChainIDPrime} {
				requestURL := fmt.Sprintf("%s/api/OracleState/Get?chainId=%s", apiURL, chainID)

				currentState, err := cardanofw.GetOracleState(ctx, requestURL, apiKey)
				if err != nil || currentState == nil {
					break outerLoop
				}

				multisigAddr, feeAddr := "", ""
				sumMultisig, sumFee, desiredAmount := uint64(0), uint64(0), uint64(0)

				switch chainID {
				case cardanofw.ChainIDPrime:
					multisigAddr, feeAddr = apex.PrimeInfo.MultisigAddr, apex.PrimeInfo.FeeAddr
					desiredAmount = apex.Config.PrimeConfig.FundAmount
				case cardanofw.ChainIDVector:
					multisigAddr, feeAddr = apex.VectorInfo.MultisigAddr, apex.VectorInfo.FeeAddr
					desiredAmount = apex.Config.VectorConfig.FundAmount
				}

				for _, utxo := range currentState.Utxos {
					switch utxo.Address {
					case multisigAddr:
						sumMultisig += utxo.Amount
					case feeAddr:
						sumFee += utxo.Amount
					}
				}

				if sumMultisig != 0 || sumFee != 0 {
					fmt.Printf("%s sums: %d, %d\n", requestURL, sumMultisig, sumFee)
				}

				if sumMultisig != desiredAmount || sumFee != desiredAmount || currentState.BlockSlot == 0 {
					break outerLoop
				} else {
					goodOraclesCount++
				}
			}
		}
	}
}

func TestE2E_ApexBridge_SingleBridging(t *testing.T) {
	if cardanofw.ShouldSkipE2RRedundantTests() {
		t.Skip()
	}

	ctx, cncl := context.WithCancel(context.Background())
	defer cncl()

	primeConfig, vectorConfig := cardanofw.NewPrimeChainConfig(), cardanofw.NewVectorChainConfig(true)
	primeConfig.PremineAmount = 500_000_000
	vectorConfig.PremineAmount = 500_000_000

	apex := cardanofw.SetupAndRunApexBridge(
		t, ctx,
		cardanofw.WithUserCnt(1),
		cardanofw.WithPrimeConfig(primeConfig),
		cardanofw.WithVectorConfig(vectorConfig),
	)

	defer require.True(t, apex.ApexBridgeProcessesRunning())

	sendAmountDfm := cardanofw.ApexToDfm(big.NewInt(1))

	e2ehelper.ExecuteSingleBridging(
		t, ctx, apex, apex.Users[0], apex.Users[0], cardanofw.ChainIDPrime, cardanofw.ChainIDVector, sendAmountDfm)
}

func TestE2E_ApexBridge_BatchRecreated(t *testing.T) {
	if cardanofw.ShouldSkipE2RRedundantTests() {
		t.Skip()
	}

	const (
		apiKey = "test_api_key"
	)

	ctx, cncl := context.WithCancel(context.Background())
	defer cncl()

	primeConfig, vectorConfig := cardanofw.NewPrimeChainConfig(), cardanofw.NewVectorChainConfig(true)
	primeConfig.FundAmount = 500_000_000
	vectorConfig.FundAmount = 500_000_000
	primeConfig.TTLInc, primeConfig.SlotRoundingThreshold = 1, 20
	vectorConfig.TTLInc, vectorConfig.SlotRoundingThreshold = 1, 30

	apex := cardanofw.SetupAndRunApexBridge(
		t, ctx,
		cardanofw.WithPrimeConfig(primeConfig),
		cardanofw.WithVectorConfig(vectorConfig),
		cardanofw.WithAPIKey(apiKey),
		cardanofw.WithUserCnt(1),
	)

	defer require.True(t, apex.ApexBridgeProcessesRunning())

	user := apex.Users[0]

	sendAmount := uint64(1_000_000)

	// Initiate bridging PRIME -> VECTOR
	txHash, err := apex.SubmitBridgingRequest(
		ctx, cardanofw.ChainIDPrime, cardanofw.ChainIDVector, user, new(big.Int).SetUint64(sendAmount), user)
	require.NoError(t, err)

	_, timeout := cardanofw.WaitForBatchState(
		ctx, apex, cardanofw.ChainIDPrime, txHash, apiKey, false, true,
		cardanofw.BatchStateIncludedInBatch, cardanofw.BatchStateSubmittedToDestination)

	require.False(t, timeout)
}

func TestE2E_ApexBridge_Over_Max_Allowed_To_Bridge(t *testing.T) {
	if cardanofw.ShouldSkipE2RRedundantTests() {
		t.Skip()
	}

	const (
		apiKey = "test_api_key"
	)

	ctx, cncl := context.WithCancel(context.Background())
	defer cncl()

	apex := cardanofw.SetupAndRunApexBridge(
		t, ctx,
		cardanofw.WithAPIKey(apiKey),
		cardanofw.WithUserCnt(1),
		cardanofw.WithNexusEnabled(true),
		cardanofw.WithCustomConfigHandlers(func(_ *cardanofw.ApexSystem, mp map[string]interface{}) {
			setting := cardanofw.GetMapFromInterfaceKey(mp, "bridgingSettings")
			setting["maxAmountAllowedToBridge"] = new(big.Int).SetUint64(5_000_000)
		}, nil),
	)

	defer require.True(t, apex.ApexBridgeProcessesRunning())

	var (
		user             = apex.Users[0]
		apexSendAmount   = cardanofw.ApexToDfm(big.NewInt(10))
		bridgingRequests = []struct {
			src    string
			dest   string
			sender *cardanofw.TestApexUser
		}{
			{src: cardanofw.ChainIDPrime, dest: cardanofw.ChainIDVector, sender: apex.Users[0]},
			{src: cardanofw.ChainIDVector, dest: cardanofw.ChainIDPrime, sender: apex.Users[0]},
			{src: cardanofw.ChainIDNexus, dest: cardanofw.ChainIDPrime, sender: apex.Users[0]},
		}
		txHashes               = make([]string, len(bridgingRequests))
		beforeSendingAmountDfm = make([]*big.Int, len(bridgingRequests))
	)

	var wg sync.WaitGroup

	for idx, br := range bridgingRequests {
		wg.Add(1)

		go func(i int, src string, dest string, sender *cardanofw.TestApexUser) {
			defer wg.Done()

			var err error

			beforeSendingAmountDfm[i], err = apex.GetBalance(ctx, user, src)
			require.NoError(t, err)

			txHashes[i], err = apex.SubmitBridgingRequest(ctx, src, dest, sender, apexSendAmount, user)
			require.NoError(t, err)

			fmt.Printf("Bridging request: %v to %v sent. hash: %s\n", src, dest, txHashes[i])
		}(idx, br.src, br.dest, br.sender)
	}

	wg.Wait()

	for idx, br := range bridgingRequests {
		wg.Add(1)

		go func() {
			defer wg.Done()

			lowerBoundaryDfm := new(big.Int).Sub(beforeSendingAmountDfm[idx], apexSendAmount)

			fmt.Printf("Tx hash: %s, lowerBoundaryDfm: %d, higherBoundaryDfm: %d\n", txHashes[idx], lowerBoundaryDfm, beforeSendingAmountDfm)

			err := apex.WaitForAmountInRange(ctx, apex.Users[0], br.src, lowerBoundaryDfm, beforeSendingAmountDfm[idx],
				60, time.Second*30)
			require.NoError(t, err)
		}()
	}

	wg.Wait()
}

func TestE2E_FundAmount(t *testing.T) {
	if cardanofw.ShouldSkipE2RRedundantTests() {
		t.Skip()
	}

	const (
		apiKey           = "test_api_key"
		userCnt          = 10
		fundAmountPrime  = 100_000_000
		fundAmountVector = 100_000_000
	)

	ctx, cncl := context.WithCancel(context.Background())
	defer cncl()

	primeConfig, vectorConfig := cardanofw.NewPrimeChainConfig(), cardanofw.NewVectorChainConfig(true)
	primeConfig.FundAmount = 1_000_000
	vectorConfig.FundAmount = 1_000_000

	apex := cardanofw.SetupAndRunApexBridge(
		t, ctx,
		cardanofw.WithPrimeConfig(primeConfig),
		cardanofw.WithVectorConfig(vectorConfig),
		cardanofw.WithAPIKey(apiKey),
		cardanofw.WithUserCnt(userCnt),
	)

	defer require.True(t, apex.ApexBridgeProcessesRunning())

	user := apex.Users[userCnt-1]

	testCases := []struct {
		name       string
		sendAmount *big.Int
		fromChain  cardanofw.ChainID
		toChain    cardanofw.ChainID
		fundAmount int64
	}{
		{
			name:       "From prime to vector - not enough funds",
			sendAmount: new(big.Int).SetUint64(5_000_000),
			fromChain:  cardanofw.ChainIDPrime,
			toChain:    cardanofw.ChainIDVector,
			fundAmount: fundAmountVector,
		},
		{
			name:       "From vector to prime - not enough funds",
			sendAmount: new(big.Int).SetUint64(15_000_000),
			fromChain:  cardanofw.ChainIDVector,
			toChain:    cardanofw.ChainIDPrime,
			fundAmount: fundAmountPrime,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			prevAmount, err := apex.GetBalance(ctx, user, tc.toChain)
			require.NoError(t, err)

			fmt.Printf("prevAmount %v\n", prevAmount)

			expectedAmount := new(big.Int).Set(tc.sendAmount)
			expectedAmount.Add(expectedAmount, prevAmount)

			txHash, err := apex.SubmitBridgingRequest(
				ctx, tc.fromChain, tc.toChain, user, tc.sendAmount, user)
			require.NoError(t, err)

			fmt.Printf("Tx sent. hash: %s. %v - expectedAmount\n", txHash, expectedAmount)

			err = apex.WaitForExactAmount(ctx, user, tc.toChain, expectedAmount, 20, time.Second*10)
			require.Error(t, err)

			require.NoError(t, apex.FundChainHotWallet(ctx, tc.toChain, big.NewInt(tc.fundAmount)))

			txHash, err = apex.SubmitBridgingRequest(
				ctx, tc.fromChain, tc.toChain, user, tc.sendAmount, user)
			require.NoError(t, err)

			fmt.Printf("Tx sent. hash: %s. %v - expectedAmount\n", txHash, expectedAmount)

			err = apex.WaitForExactAmount(ctx, user, tc.toChain, expectedAmount, 20, time.Second*10)
			require.NoError(t, err)
		})
	}
}

func TestE2E_ApexBridge_InvalidScenarios(t *testing.T) {
	const (
		apiKey  = "test_api_key"
		userCnt = 15
	)

	ctx, cncl := context.WithCancel(context.Background())
	defer cncl()

	primeConfig, vectorConfig := cardanofw.NewPrimeChainConfig(), cardanofw.NewVectorChainConfig(true)
	primeConfig.PremineAmount = 500_000_000
	vectorConfig.PremineAmount = 500_000_000

	apex := cardanofw.SetupAndRunApexBridge(
		t, ctx,
		cardanofw.WithAPIKey(apiKey),
		cardanofw.WithUserCnt(userCnt),
		cardanofw.WithPrimeConfig(primeConfig),
		cardanofw.WithVectorConfig(vectorConfig),
	)

	defer require.True(t, apex.ApexBridgeProcessesRunning())

	user := apex.Users[0]

	t.Run("Submitted invalid metadata - wrong label", func(t *testing.T) {
		sendAmount := uint64(1_000_000)
		feeAmount := uint64(1_100_000)

		metadata := map[string]interface{}{
			"0": map[string]interface{}{"whatever": "2"},
		}

		bridgingRequestMetadata, err := json.Marshal(metadata)
		require.NoError(t, err)

		txHash, err := apex.SubmitTx(ctx, cardanofw.ChainIDPrime, user, apex.PrimeInfo.MultisigAddr,
			new(big.Int).SetUint64(sendAmount+feeAmount), nil, bridgingRequestMetadata)
		require.NoError(t, err)

		fmt.Printf("Tx sent. hash: %s\n", txHash)

		_, err = cardanofw.WaitForRequestStates(
			ctx, apex, cardanofw.ChainIDPrime, txHash,
			apex.Config.APIKey, nil, cardanofw.DefaultRequestStateTimeoutSec)
		require.Error(t, err)
		require.ErrorContains(t, err, "timeout")
	})

	t.Run("Submitted invalid metadata - sliced off", func(t *testing.T) {
		PrimeToVectorInvalidMetadataSlicedOff(t, ctx, apex, user)
	})

	t.Run("Submitted not enough funds - invalid send amount", func(t *testing.T) {
		sendAmount := uint64(800_000)
		feeAmount := uint64(1_100_000)

		beforeSendingAmountDfm, err := apex.GetBalance(ctx, user, cardanofw.ChainIDPrime)
		require.NoError(t, err)

		fmt.Println("beforeSendingAmountDfm", beforeSendingAmountDfm)

		metadata, err := apex.GetChainMust(t, cardanofw.ChainIDPrime).CreateMetadata(
			user.GetAddress(cardanofw.ChainIDPrime), cardanofw.ChainIDVector,
			[]sendtx.BridgingTxReceiver{
				{
					Addr:   user.GetAddress(cardanofw.ChainIDVector),
					Amount: sendAmount - feeAmount,
				},
			}, feeAmount)
		require.NoError(t, err)

		txHash, err := apex.SubmitTx(ctx, cardanofw.ChainIDPrime, user, apex.PrimeInfo.MultisigAddr,
			new(big.Int).SetUint64(sendAmount), nil, metadata)
		require.NoError(t, err)

		fmt.Printf("Tx sent. hash: %s\n", txHash)

		cardanofw.WaitForInvalidState(t, ctx, apex, cardanofw.ChainIDPrime, txHash, apex.Config.APIKey, cardanofw.DefaultRequestStateTimeoutSec)
	})
}

func TestE2E_ApexBridge_InvalidScenarios_RefundDisabled(t *testing.T) {
	const (
		apiKey  = "test_api_key"
		userCnt = 15

		requestStateTimeoutSec = 600
		retryDelaySec          = 5

		bridgingFee = uint64(1_000_010)
	)

	ctx, cncl := context.WithCancel(context.Background())

	defer cncl()

	primeConfig, vectorConfig := cardanofw.NewPrimeChainConfig(), cardanofw.NewVectorChainConfig(true)
	primeConfig.PremineAmount = 500_000_000
	vectorConfig.PremineAmount = 500_000_000

	apex := cardanofw.SetupAndRunApexBridge(
		t, ctx,
		cardanofw.WithAPIKey(apiKey),
		cardanofw.WithUserCnt(userCnt),
		cardanofw.WithPrimeConfig(primeConfig),
		cardanofw.WithVectorConfig(vectorConfig),
		cardanofw.WithCustomConfigHandlers(func(_ *cardanofw.ApexSystem, mp map[string]interface{}) {
			mp["refundEnabled"] = false
		}, nil),
	)

	defer require.True(t, apex.ApexBridgeProcessesRunning())

	user := apex.Users[0]

	primeTestConfig := newTestConfig(t, apex.Config.PrimeConfig, &apex.PrimeInfo, cardanofw.ChainIDVector, bridgingFee)

	t.Run("Mismatch submitted and receiver amounts", func(t *testing.T) {
		executeInvalidMismatchSendLovelaceAmount(t, ctx, apex, primeTestConfig, user, requestStateTimeoutSec, retryDelaySec, false)
	})

	t.Run("Multiple submitters mismatch submitted and receiver amounts", func(t *testing.T) {
		executeInvalidMismatchSendAmountMultipleInstances(t, ctx, apex, primeTestConfig, requestStateTimeoutSec, retryDelaySec, false)
	})

	t.Run("Multiple submitters mismatch submitted and receiver amounts parallel", func(t *testing.T) {
		executeInvalidMismatchSendAmountMultipleInstancesParalel(t, ctx, apex, primeTestConfig, requestStateTimeoutSec, retryDelaySec, false)
	})

	t.Run("Submitted invalid metadata - wrong type", func(t *testing.T) {
		executeInvalidMetadataType(t, ctx, apex, primeTestConfig, user, requestStateTimeoutSec, retryDelaySec, false)
	})

	t.Run("Submitted invalid metadata - invalid destination", func(t *testing.T) {
		executeInvalidDestination(t, ctx, apex, primeTestConfig, user, requestStateTimeoutSec, retryDelaySec, false)
	})

	t.Run("Submitted invalid metadata - invalid sender", func(t *testing.T) {
		executeInvalidMetadataInvalidSender(t, ctx, apex, primeTestConfig, user, requestStateTimeoutSec)
	})

	t.Run("Submitted invalid metadata - empty tx", func(t *testing.T) {
		executeInvalidEmptyReceivers(t, ctx, apex, primeTestConfig, user, requestStateTimeoutSec, retryDelaySec, false)
	})

	t.Run("Submitted with tokens to bridging addr", func(t *testing.T) {
		sendAmount := uint64(5_000_000)
		feeAmount := uint64(1_100_000)

		minterUser := apex.Users[userCnt-1]

		brSubmitterUser, err := cardanofw.NewTestApexUser(
			apex.Config.PrimeConfig.NetworkType, false, 0, false)
		require.NoError(t, err)

		minterWallet, _ := minterUser.GetCardanoWallet(cardanofw.ChainIDPrime)

		tokensFunded, err := cardanofw.FundUserWithToken(
			ctx, apex, cardanofw.ChainIDPrime,
			minterWallet, brSubmitterUser,
			cardanofw.DefaultTokenName, cardanofw.DefaultTokenMintAmount,
			uint64(10_000_000), uint64(1_000_000))
		require.NoError(t, err)

		metadata, err := apex.GetChainMust(t, cardanofw.ChainIDPrime).CreateMetadata(
			user.GetAddress(cardanofw.ChainIDPrime), cardanofw.ChainIDVector,
			[]sendtx.BridgingTxReceiver{
				{
					Addr:   user.GetAddress(cardanofw.ChainIDVector),
					Amount: sendAmount - feeAmount,
				},
			}, feeAmount)
		require.NoError(t, err)

		txHash, err := apex.SubmitTx(ctx, cardanofw.ChainIDPrime, brSubmitterUser, apex.PrimeInfo.MultisigAddr,
			new(big.Int).SetUint64(sendAmount), []infrawallet.TokenAmount{*tokensFunded}, metadata)
		require.NoError(t, err)

		cardanofw.WaitForInvalidState(t, ctx, apex, cardanofw.ChainIDPrime, txHash, apiKey, 0)
	})
}

func TestE2E_ApexBridge_ValidScenarios(t *testing.T) {
	const (
		apiKey  = "test_api_key"
		userCnt = 40
	)

	ctx, cncl := context.WithCancel(context.Background())
	defer cncl()

	primerConfig, vectorConfig := cardanofw.NewPrimeChainConfig(), cardanofw.NewVectorChainConfig(true)
	primerConfig.UseIndexer = true
	vectorConfig.UseIndexer = true

	apex := cardanofw.SetupAndRunApexBridge(
		t, ctx,
		cardanofw.WithAPIKey(apiKey),
		cardanofw.WithUserCnt(userCnt),
		cardanofw.WithPrimeConfig(primerConfig),
		cardanofw.WithVectorConfig(vectorConfig),
	)

	defer require.True(t, apex.ApexBridgeProcessesRunning())

	user := apex.Users[userCnt-1]

	fmt.Println("prime user addr: ", user.PrimeAddress)
	fmt.Println("vector user addr: ", user.VectorAddress)
	fmt.Println("prime multisig addr: ", apex.PrimeInfo.MultisigAddr)
	fmt.Println("prime fee addr: ", apex.PrimeInfo.FeeAddr)
	fmt.Printf("prime socket path: %s\n", apex.PrimeInfo.SocketPath)
	fmt.Println("vector multisig addr: ", apex.VectorInfo.MultisigAddr)
	fmt.Println("vector fee addr: ", apex.VectorInfo.FeeAddr)
	fmt.Printf("vector socket path: %s\n", apex.VectorInfo.SocketPath)

	t.Run("Submitter has tokens", func(t *testing.T) {
		if cardanofw.ShouldSkipE2RRedundantTests() {
			t.Skip()
		}

		t.Cleanup(func() {
			apex.ResetIndexers()
		})

		sendAmountDfm := big.NewInt(5_000_000)

		minterUser := apex.Users[userCnt-2]

		brSubmitterUser, err := cardanofw.NewTestApexUser(
			apex.Config.PrimeConfig.NetworkType, false, 0, false)
		require.NoError(t, err)

		minterWallet, _ := minterUser.GetCardanoWallet(cardanofw.ChainIDPrime)

		_, err = cardanofw.FundUserWithToken(
			ctx, apex, cardanofw.ChainIDPrime,
			minterWallet, brSubmitterUser,
			cardanofw.DefaultTokenName, cardanofw.DefaultTokenMintAmount,
			uint64(10_000_000), uint64(1_000_000))
		require.NoError(t, err)

		e2ehelper.ExecuteSingleBridging(
			t, ctx, apex, brSubmitterUser, user, cardanofw.ChainIDPrime, cardanofw.ChainIDVector, sendAmountDfm)
	})

	t.Run("Submitted with tokens to bridging addr - confirming that batcher functions", func(t *testing.T) {
		if cardanofw.ShouldSkipE2RRedundantTests() {
			t.Skip()
		}

		t.Cleanup(func() {
			apex.ResetIndexers()
		})

		sendAmount := uint64(5_000_000)
		feeAmount := uint64(1_100_000)

		minterUser := apex.Users[userCnt-3]

		brSubmitterUser, err := cardanofw.NewTestApexUser(
			apex.Config.PrimeConfig.NetworkType, false, 0, false)
		require.NoError(t, err)

		minterWallet, _ := minterUser.GetCardanoWallet(cardanofw.ChainIDPrime)

		tokensFunded, err := cardanofw.FundUserWithToken(
			ctx, apex, cardanofw.ChainIDPrime,
			minterWallet, brSubmitterUser,
			cardanofw.DefaultTokenName, cardanofw.DefaultTokenMintAmount,
			uint64(10_000_000), uint64(1_000_000))
		require.NoError(t, err)

		metadata, err := apex.GetChainMust(t, cardanofw.ChainIDPrime).CreateMetadata(
			user.GetAddress(cardanofw.ChainIDPrime), cardanofw.ChainIDVector,
			[]sendtx.BridgingTxReceiver{
				{
					Addr:   user.GetAddress(cardanofw.ChainIDVector),
					Amount: sendAmount - feeAmount,
				},
			}, feeAmount)
		require.NoError(t, err)

		beforeSendingAmountDfm, err := apex.GetBalance(ctx, brSubmitterUser, cardanofw.ChainIDPrime)
		require.NoError(t, err)

		txHash, err := apex.SubmitTx(ctx, cardanofw.ChainIDPrime, brSubmitterUser, apex.PrimeInfo.MultisigAddr,
			new(big.Int).SetUint64(sendAmount), []infrawallet.TokenAmount{*tokensFunded}, metadata)
		require.NoError(t, err)

		lowerBoundaryDfm := new(big.Int).Sub(beforeSendingAmountDfm, new(big.Int).SetUint64(sendAmount+feeAmount))

		fmt.Printf("Tx sent. hash: %s, lowerBoundaryDfm: %d, higherBoundaryDfm: %d\n", txHash, lowerBoundaryDfm, beforeSendingAmountDfm)

		err = apex.WaitForAmountInRange(ctx, brSubmitterUser, cardanofw.ChainIDPrime, lowerBoundaryDfm, beforeSendingAmountDfm,
			60, time.Second*30)
		require.NoError(t, err)

		const (
			sendAmountVec = uint64(1_000_000)
			instances     = 10
		)

		e2ehelper.ExecuteBridgingWaitAfterSubmits(
			t, ctx, apex, instances, minterUser,
			cardanofw.ChainIDVector, cardanofw.ChainIDPrime, new(big.Int).SetUint64(sendAmountVec))
	})

	t.Run("From prime to vector wait for each submit", func(t *testing.T) {
		if cardanofw.ShouldSkipE2RRedundantTests() {
			t.Skip()
		}

		t.Cleanup(func() {
			apex.ResetIndexers()
		})

		const (
			sendAmount = uint64(1_000_000)
			instances  = 5
		)

		e2ehelper.ExecuteBridgingOneByOneWaitOnOtherSide(
			t, ctx, apex, instances, user, cardanofw.ChainIDPrime, cardanofw.ChainIDVector, new(big.Int).SetUint64(sendAmount))
	})

	t.Run("From prime to vector one by one", func(t *testing.T) {
		if cardanofw.ShouldSkipE2RRedundantTests() {
			t.Skip()
		}

		t.Cleanup(func() {
			apex.ResetIndexers()
		})

		const (
			instances  = 5
			sendAmount = uint64(1_000_005)
		)

		e2ehelper.ExecuteBridgingWaitAfterSubmits(
			t, ctx, apex, instances, user, cardanofw.ChainIDPrime, cardanofw.ChainIDVector, new(big.Int).SetUint64(sendAmount))
	})

	t.Run("From prime to vector parallel", func(t *testing.T) {
		if cardanofw.ShouldSkipE2RRedundantTests() {
			t.Skip()
		}

		t.Cleanup(func() {
			apex.ResetIndexers()
		})

		const (
			sendAmount = uint64(1_000_000)
			instances  = 5
		)

		e2ehelper.ExecuteBridging(
			t, ctx, apex, 1, apex.Users[:instances], []*cardanofw.TestApexUser{user},
			[]string{cardanofw.ChainIDPrime},
			map[string][]string{
				cardanofw.ChainIDPrime: {cardanofw.ChainIDVector},
			}, new(big.Int).SetUint64(sendAmount))
	})

	t.Run("From vector to prime one by one", func(t *testing.T) {
		if cardanofw.ShouldSkipE2RRedundantTests() {
			t.Skip()
		}

		t.Cleanup(func() {
			apex.ResetIndexers()
		})

		const (
			sendAmount = uint64(1_000_000)
			instances  = 5
		)

		e2ehelper.ExecuteBridgingWaitAfterSubmits(
			t, ctx, apex, instances, user, cardanofw.ChainIDVector, cardanofw.ChainIDPrime, new(big.Int).SetUint64(sendAmount))
	})

	t.Run("From vector to prime parallel", func(t *testing.T) {
		if cardanofw.ShouldSkipE2RRedundantTests() {
			t.Skip()
		}

		t.Cleanup(func() {
			apex.ResetIndexers()
		})

		const (
			instances  = 5
			sendAmount = uint64(1_000_000)
		)

		e2ehelper.ExecuteBridging(
			t, ctx, apex, 1, apex.Users[:instances], []*cardanofw.TestApexUser{user},
			[]string{cardanofw.ChainIDVector},
			map[string][]string{
				cardanofw.ChainIDVector: {cardanofw.ChainIDPrime},
			}, new(big.Int).SetUint64(sendAmount))
	})

	t.Run("From prime to vector sequential and parallel", func(t *testing.T) {
		if cardanofw.ShouldSkipE2RRedundantTests() {
			t.Skip()
		}

		t.Cleanup(func() {
			apex.ResetIndexers()
		})

		const (
			sequentialInstances = 5
			parallelInstances   = 10
			sendAmount          = uint64(1_000_000)
		)

		e2ehelper.ExecuteBridging(
			t, ctx, apex, sequentialInstances, apex.Users[:parallelInstances], []*cardanofw.TestApexUser{user},
			[]string{cardanofw.ChainIDPrime},
			map[string][]string{
				cardanofw.ChainIDPrime: {cardanofw.ChainIDVector},
			}, new(big.Int).SetUint64(sendAmount))
	})

	t.Run("From prime to vector sequential and parallel with max receivers", func(t *testing.T) {
		if cardanofw.ShouldSkipE2RRedundantTests() {
			t.Skip()
		}

		t.Cleanup(func() {
			apex.ResetIndexers()
		})

		const (
			sequentialInstances = 5
			parallelInstances   = 10
		)

		PrimeToVectorSequentialAndParallelWithMaxReceivers(t, ctx, apex, sequentialInstances, parallelInstances)
	})

	t.Run("Both directions sequential", func(t *testing.T) {
		if cardanofw.ShouldSkipE2RRedundantTests() {
			t.Skip()
		}

		t.Cleanup(func() {
			apex.ResetIndexers()
		})

		const (
			instances  = 5
			sendAmount = uint64(1_000_000)
		)

		e2ehelper.ExecuteBridging(
			t, ctx, apex, instances,
			[]*cardanofw.TestApexUser{apex.Users[0]},
			[]*cardanofw.TestApexUser{user},
			[]string{cardanofw.ChainIDPrime, cardanofw.ChainIDVector},
			map[string][]string{
				cardanofw.ChainIDPrime:  {cardanofw.ChainIDVector},
				cardanofw.ChainIDVector: {cardanofw.ChainIDPrime},
			}, new(big.Int).SetUint64(sendAmount))
	})

	t.Run("Both directions sequential and parallel - one node goes off in the middle", func(t *testing.T) {
		const (
			sequentialInstances  = 5
			parallelInstances    = 6
			stopAfter            = time.Second * 60
			validatorStoppingIdx = 1
			sendAmount           = uint64(1_000_000)
		)

		t.Cleanup(func() {
			apex.ResetIndexers()

			_ = apex.GetValidator(t, validatorStoppingIdx).Stop() // make sure it was stopped
			require.NoError(t, apex.GetValidator(t, validatorStoppingIdx).Start(ctx, false))
		})

		e2ehelper.ExecuteBridging(
			t, ctx, apex, sequentialInstances,
			apex.Users[:parallelInstances],
			[]*cardanofw.TestApexUser{user},
			[]string{cardanofw.ChainIDPrime, cardanofw.ChainIDVector},
			map[string][]string{
				cardanofw.ChainIDPrime:  {cardanofw.ChainIDVector},
				cardanofw.ChainIDVector: {cardanofw.ChainIDPrime},
			}, new(big.Int).SetUint64(sendAmount),
			e2ehelper.WithWaitForUnexpectedBridges(true),
			e2ehelper.WithRestartValidatorsConfig([]e2ehelper.RestartValidatorsConfig{
				{WaitTime: stopAfter, StopIndxs: []int{validatorStoppingIdx}},
			}))
	})

	t.Run("Both directions sequential and parallel - two nodes goes off in the middle and then one comes back", func(t *testing.T) {
		const (
			sequentialInstances   = 5
			parallelInstances     = 10
			stopAfter             = time.Second * 60
			startAgainAfter       = time.Second * 120
			validatorStoppingIdx1 = 1
			validatorStoppingIdx2 = 2
			sendAmount            = uint64(1_000_000)
		)

		t.Cleanup(func() {
			apex.ResetIndexers()

			_ = apex.GetValidator(t, validatorStoppingIdx2).Stop() // make sure it was stopped
			require.NoError(t, apex.GetValidator(t, validatorStoppingIdx2).Start(ctx, false))
		})

		e2ehelper.ExecuteBridging(
			t, ctx, apex, sequentialInstances,
			apex.Users[:parallelInstances],
			[]*cardanofw.TestApexUser{user},
			[]string{cardanofw.ChainIDPrime, cardanofw.ChainIDVector},
			map[string][]string{
				cardanofw.ChainIDPrime:  {cardanofw.ChainIDVector},
				cardanofw.ChainIDVector: {cardanofw.ChainIDPrime},
			}, new(big.Int).SetUint64(sendAmount),
			e2ehelper.WithWaitForUnexpectedBridges(true),
			e2ehelper.WithRestartValidatorsConfig([]e2ehelper.RestartValidatorsConfig{
				{WaitTime: stopAfter, StopIndxs: []int{validatorStoppingIdx1, validatorStoppingIdx2}},
				{WaitTime: startAgainAfter, StartIndxs: []int{validatorStoppingIdx1}},
			}))
	})

	t.Run("Both directions sequential and parallel - 4 blade nodes goes off in the middle", func(t *testing.T) {
		if cardanofw.ShouldSkipE2RRedundantTests() {
			t.Skip()
		}

		t.Cleanup(func() {
			apex.ResetIndexers()
		})

		const (
			sequentialInstances   = 5
			parallelInstances     = 10
			stopAfter             = time.Second * 120
			restartAfter          = time.Second * 800
			validatorStoppingIdx1 = 1
			validatorStoppingIdx2 = 2
			sendAmount            = uint64(1_000_000)
		)

		e2ehelper.ExecuteBridging(
			t, ctx, apex, sequentialInstances,
			apex.Users[:parallelInstances],
			[]*cardanofw.TestApexUser{user},
			[]string{cardanofw.ChainIDPrime, cardanofw.ChainIDVector},
			map[string][]string{
				cardanofw.ChainIDPrime:  {cardanofw.ChainIDVector},
				cardanofw.ChainIDVector: {cardanofw.ChainIDPrime},
			}, new(big.Int).SetUint64(sendAmount),
			e2ehelper.WithWaitForUnexpectedBridges(true),
			e2ehelper.WithTimeoutConfig(e2ehelper.NewTimeoutConfig(
				e2ehelper.WithBridgingNumRetries(500),
				e2ehelper.WithBridgingRetryWaitTime(10*time.Second),
			)),
			e2ehelper.WithRestartValidatorsConfig([]e2ehelper.RestartValidatorsConfig{
				{WaitTime: stopAfter, StopIndxs: []int{0, 1}, ExecutableOption: e2ehelper.Blade},
				{WaitTime: restartAfter, StopIndxs: []int{2, 3}, StartIndxs: []int{0, 1, 2, 3}, ExecutableOption: e2ehelper.Blade},
			}))
	})

	t.Run("Both directions sequential and parallel", func(t *testing.T) {
		const (
			sequentialInstances = 5
			parallelInstances   = 6
		)

		t.Cleanup(func() {
			apex.ResetIndexers()
		})

		PrimeVectorBothDirectionsSequentialAndParallel(t, ctx, apex, user, sequentialInstances, parallelInstances)
	})
}

func TestE2E_ApexBridge_Fund_Defund(t *testing.T) {
	if cardanofw.ShouldSkipE2RRedundantTests() {
		t.Skip()
	}

	const (
		apiKey       = "test_api_key"
		userCnt      = 10
		feeAmountDfm = 1_100_000
	)

	var (
		chains = []string{cardanofw.ChainIDPrime, cardanofw.ChainIDVector, cardanofw.ChainIDNexus}
	)

	type bridingRequest struct {
		src         string
		dest        string
		sender      *cardanofw.TestApexUser
		amount      *big.Int
		receiverIdx uint
	}

	createBridgingData := func(ctx context.Context, apex *cardanofw.ApexSystem,
		bridgingRequests []*bridingRequest, receivers map[uint]*cardanofw.TestApexUser,
		defundReceiver *cardanofw.TestApexUser, defundAmount *big.Int) (
		map[chainStageKey]*big.Int, map[chainStageKey]*big.Int,
		map[chainStageKey]*cardanofw.TestApexUser,
		map[chainStageKey]*big.Int, map[chainStageKey]*big.Int,
		map[chainStageKey]*cardanofw.TestApexUser,
	) {
		var (
			chainPrevAmounts     = make(map[chainStageKey]*big.Int)
			chainExpectedAmounts = make(map[chainStageKey]*big.Int)
			chainReceivers       = make(map[chainStageKey]*cardanofw.TestApexUser)

			defundReceiversPrevAmount     = make(map[chainStageKey]*big.Int)
			defundReceiversExpectedAmount = make(map[chainStageKey]*big.Int)
			defundReceivers               = make(map[chainStageKey]*cardanofw.TestApexUser)
		)

		for _, br := range bridgingRequests {
			key := chainStageKey{chain: br.dest, receiver: br.receiverIdx}
			if _, exists := chainPrevAmounts[key]; !exists {
				prevAmount, err := apex.GetBalance(ctx, receivers[br.receiverIdx], br.dest)
				require.NoError(t, err)

				chainPrevAmounts[key] = prevAmount
			}

			if _, exists := chainExpectedAmounts[key]; !exists {
				chainExpectedAmounts[key] = big.NewInt(0)
			}

			chainExpectedAmounts[key].Add(chainExpectedAmounts[key], cardanofw.ApexToDfm(br.amount))

			if _, exists := chainReceivers[key]; !exists {
				chainReceivers[key] = receivers[br.receiverIdx]
			}

			if defundAmount != nil && defundReceiver != nil {
				if _, exists := defundReceiversPrevAmount[key]; !exists {
					prevAmount, err := apex.GetBalance(ctx, defundReceiver, br.dest)
					require.NoError(t, err)

					defundReceiversPrevAmount[key] = prevAmount
				}

				if _, exist := defundReceiversExpectedAmount[key]; !exist {
					defundReceiversExpectedAmount[key] = big.NewInt(0)
				}

				defundReceiversExpectedAmount[key].Add(defundReceiversExpectedAmount[key], cardanofw.ApexToDfm(defundAmount))

				if _, exists := defundReceivers[key]; !exists {
					defundReceivers[key] = defundReceiver
				}
			}
		}

		return chainPrevAmounts, chainExpectedAmounts, chainReceivers, defundReceiversPrevAmount, defundReceiversExpectedAmount, defundReceivers
	}

	bridgeTransactions := func(ctx context.Context, apex *cardanofw.ApexSystem,
		bridgingRequests []*bridingRequest, receivers map[uint]*cardanofw.TestApexUser,
	) {
		var wg sync.WaitGroup

		for _, br := range bridgingRequests {
			wg.Add(1)

			go func(src string, dest string, sender *cardanofw.TestApexUser, receiver *cardanofw.TestApexUser, amount *big.Int) {
				defer wg.Done()

				txHash, err := apex.SubmitBridgingRequest(ctx, src, dest, sender, amount, receiver)
				require.NoError(t, err)

				fmt.Printf("Bridging request: %v to %v sent. hash: %s\n", src, dest, txHash)
			}(br.src, br.dest, br.sender, receivers[br.receiverIdx], cardanofw.ApexToDfm(br.amount))
		}

		wg.Wait()
	}

	t.Run("Fund_Parallel_Send_BRs_Then_Full_Fund", func(t *testing.T) {
		ctx, cncl := context.WithCancel(context.Background())
		defer cncl()

		primeConfig, vectorConfig, nexusConfig := cardanofw.NewPrimeChainConfig(),
			cardanofw.NewVectorChainConfig(true), cardanofw.NewNexusChainConfig(true)
		primeConfig.FundAmount = 0
		vectorConfig.FundAmount = 0
		nexusConfig.FundAmount = big.NewInt(0)

		apex := cardanofw.SetupAndRunApexBridge(
			t, ctx,
			cardanofw.WithAPIKey(apiKey),
			cardanofw.WithUserCnt(userCnt),
			cardanofw.WithPrimeConfig(primeConfig),
			cardanofw.WithVectorConfig(vectorConfig),
			cardanofw.WithNexusConfig(nexusConfig),
		)

		defer require.True(t, apex.ApexBridgeProcessesRunning())

		var (
			bridgingRequests = []*bridingRequest{
				{src: cardanofw.ChainIDPrime, dest: cardanofw.ChainIDVector, sender: apex.Users[0], amount: big.NewInt(1), receiverIdx: 0},
				{src: cardanofw.ChainIDPrime, dest: cardanofw.ChainIDNexus, sender: apex.Users[1], amount: big.NewInt(1), receiverIdx: 0},
				{src: cardanofw.ChainIDVector, dest: cardanofw.ChainIDPrime, sender: apex.Users[0], amount: big.NewInt(1), receiverIdx: 0},
				{src: cardanofw.ChainIDNexus, dest: cardanofw.ChainIDPrime, sender: apex.Users[0], amount: big.NewInt(1), receiverIdx: 0},
			}

			receivers = map[uint]*cardanofw.TestApexUser{
				0: apex.Users[userCnt-1],
			}
		)

		chainPrevAmounts, chainExpectedAmounts, chainReceivers, _, _, _ := createBridgingData(ctx, apex, bridgingRequests, receivers, nil, nil)

		bridgeTransactions(ctx, apex, bridgingRequests, receivers)

		fmt.Printf("Confirming that bridging requests will not be processed\n")

		errsPerChain := waitOnDestination(ctx, apex, chainPrevAmounts, chainExpectedAmounts, chainReceivers, 30, time.Second*10)
		for chainKey, err := range errsPerChain {
			require.Error(t, err)
			fmt.Printf("As intended, %v TXs on %v not yet arrived\n", chainExpectedAmounts[chainKey], chainKey.chain)
		}

		fundWallets(t, ctx, apex, chains, big.NewInt(100))

		errsPerChain = waitOnDestination(ctx, apex, chainPrevAmounts, chainExpectedAmounts, chainReceivers, 200, time.Second*10)
		for chainKey, err := range errsPerChain {
			require.NoError(t, err)
			fmt.Printf("%v TXs on %v confirmed\n", chainExpectedAmounts[chainKey], chainKey)
		}
	})

	t.Run("Fund_Parallel_Send_BRs_Then_Full_Fund_Two_Times_Same_Tx", func(t *testing.T) {
		ctx, cncl := context.WithCancel(context.Background())
		defer cncl()

		primeConfig, vectorConfig, nexusConfig := cardanofw.NewPrimeChainConfig(),
			cardanofw.NewVectorChainConfig(true), cardanofw.NewNexusChainConfig(true)
		primeConfig.FundAmount = 0
		vectorConfig.FundAmount = 0
		nexusConfig.FundAmount = big.NewInt(0)

		apex := cardanofw.SetupAndRunApexBridge(
			t, ctx,
			cardanofw.WithAPIKey(apiKey),
			cardanofw.WithUserCnt(userCnt),
			cardanofw.WithPrimeConfig(primeConfig),
			cardanofw.WithVectorConfig(vectorConfig),
			cardanofw.WithNexusConfig(nexusConfig),
		)

		defer require.True(t, apex.ApexBridgeProcessesRunning())

		var (
			bridgingRequests = []*bridingRequest{
				{src: cardanofw.ChainIDPrime, dest: cardanofw.ChainIDVector, sender: apex.Users[0], amount: big.NewInt(65), receiverIdx: 0},
			}

			receivers = map[uint]*cardanofw.TestApexUser{
				0: apex.Users[userCnt-1],
			}
		)

		chainPrevAmounts, chainExpectedAmounts, chainReceivers, _, _, _ := createBridgingData(ctx, apex, bridgingRequests, receivers, nil, nil)

		bridgeTransactions(ctx, apex, bridgingRequests, receivers)

		fmt.Printf("Confirming that bridging requests will not be processed\n")

		errsPerChain := waitOnDestination(ctx, apex, chainPrevAmounts, chainExpectedAmounts, chainReceivers, 30, time.Second*10)
		for chainKey, err := range errsPerChain {
			require.Error(t, err)
			fmt.Printf("As intended, %v TXs on %v not yet arrived\n", chainExpectedAmounts[chainKey], chainKey.chain)
		}

		fundWallets(t, ctx, apex, chains, big.NewInt(50))

		errsPerChain = waitOnDestination(ctx, apex, chainPrevAmounts, chainExpectedAmounts, chainReceivers, 30, time.Second*10)
		for chainKey, err := range errsPerChain {
			require.Error(t, err)
			fmt.Printf("As intended, %v TXs on %v not yet arrived\n", chainExpectedAmounts[chainKey], chainKey.chain)
		}

		fundWallets(t, ctx, apex, chains, big.NewInt(50))

		errsPerChain = waitOnDestination(ctx, apex, chainPrevAmounts, chainExpectedAmounts, chainReceivers, 200, time.Second*10)
		for chainKey, err := range errsPerChain {
			require.NoError(t, err)
			fmt.Printf("%v TXs on %v confirmed\n", chainExpectedAmounts[chainKey], chainKey)
		}
	})

	t.Run("Fund_Parallel_Send_BRs_Then_Fund_Twice", func(t *testing.T) {
		ctx, cncl := context.WithCancel(context.Background())
		defer cncl()

		primeConfig, vectorConfig, nexusConfig := cardanofw.NewPrimeChainConfig(),
			cardanofw.NewVectorChainConfig(true), cardanofw.NewNexusChainConfig(true)
		primeConfig.FundAmount = 0
		vectorConfig.FundAmount = 0
		nexusConfig.FundAmount = big.NewInt(0)

		apex := cardanofw.SetupAndRunApexBridge(
			t, ctx,
			cardanofw.WithAPIKey(apiKey),
			cardanofw.WithUserCnt(userCnt),
			cardanofw.WithPrimeConfig(primeConfig),
			cardanofw.WithVectorConfig(vectorConfig),
			cardanofw.WithNexusConfig(nexusConfig),
		)

		defer require.True(t, apex.ApexBridgeProcessesRunning())

		var (
			bridgingRequests = []*bridingRequest{
				{src: cardanofw.ChainIDPrime, dest: cardanofw.ChainIDVector, sender: apex.Users[0], amount: big.NewInt(1), receiverIdx: 0},
				{src: cardanofw.ChainIDPrime, dest: cardanofw.ChainIDVector, sender: apex.Users[1], amount: big.NewInt(100), receiverIdx: 1},
				{src: cardanofw.ChainIDPrime, dest: cardanofw.ChainIDNexus, sender: apex.Users[2], amount: big.NewInt(1), receiverIdx: 0},
				{src: cardanofw.ChainIDPrime, dest: cardanofw.ChainIDNexus, sender: apex.Users[3], amount: big.NewInt(100), receiverIdx: 1},
				{src: cardanofw.ChainIDVector, dest: cardanofw.ChainIDPrime, sender: apex.Users[0], amount: big.NewInt(1), receiverIdx: 0},
				{src: cardanofw.ChainIDVector, dest: cardanofw.ChainIDPrime, sender: apex.Users[1], amount: big.NewInt(100), receiverIdx: 1},
				{src: cardanofw.ChainIDNexus, dest: cardanofw.ChainIDPrime, sender: apex.Users[0], amount: big.NewInt(1), receiverIdx: 0},
				{src: cardanofw.ChainIDNexus, dest: cardanofw.ChainIDPrime, sender: apex.Users[1], amount: big.NewInt(100), receiverIdx: 1},
			}

			receivers = map[uint]*cardanofw.TestApexUser{
				0: apex.Users[userCnt-1],
				1: apex.Users[userCnt-2],
			}
		)

		chainPrevAmounts, chainExpectedAmounts, chainReceivers, _, _, _ := createBridgingData(ctx, apex, bridgingRequests, receivers, nil, nil)

		bridgeTransactions(ctx, apex, bridgingRequests, receivers)

		fmt.Printf("Confirming that bridging requests will not be processed\n")

		errsPerChain := waitOnDestination(ctx, apex, chainPrevAmounts, chainExpectedAmounts, chainReceivers, 30, time.Second*10)
		for chainKey, err := range errsPerChain {
			require.Error(t, err)
			fmt.Printf("As intended, %v TXs on %v not yet arrived\n", chainExpectedAmounts[chainKey], chainKey.chain)
		}

		fundWallets(t, ctx, apex, chains, big.NewInt(10))

		errsPerChain = waitOnDestination(ctx, apex, chainPrevAmounts, chainExpectedAmounts, chainReceivers, 30, time.Second*10)
		for chainKey, err := range errsPerChain {
			if chainKey.receiver == 1 {
				require.Error(t, err)
				fmt.Printf("As intended, %v TXs on %v not yet arrived\n", chainExpectedAmounts[chainKey], chainKey)
			} else {
				require.NoError(t, err)
				fmt.Printf("%v TXs on %v confirmed\n", chainExpectedAmounts[chainKey], chainKey.chain)
			}
		}

		fundWallets(t, ctx, apex, chains, big.NewInt(1000))

		errsPerChain = waitOnDestination(ctx, apex, chainPrevAmounts, chainExpectedAmounts, chainReceivers, 200, time.Second*10)
		for chainKey, err := range errsPerChain {
			require.NoError(t, err)
			fmt.Printf("%v TXs on %v confirmed\n", chainExpectedAmounts[chainKey], chainKey.chain)
		}
	})

	t.Run("Basic defund test", func(t *testing.T) {
		ctx, cncl := context.WithCancel(context.Background())
		defer cncl()

		initialFundInDfm := cardanofw.ApexToDfm(big.NewInt(100))

		primeConfig, vectorConfig, nexusConfig := cardanofw.NewPrimeChainConfig(),
			cardanofw.NewVectorChainConfig(true), cardanofw.NewNexusChainConfig(true)
		primeConfig.FundAmount = cardanofw.DfmToChainNativeTokenAmount(
			cardanofw.ChainIDPrime, initialFundInDfm).Uint64()
		vectorConfig.FundAmount = cardanofw.DfmToChainNativeTokenAmount(
			cardanofw.ChainIDVector, initialFundInDfm).Uint64()
		nexusConfig.FundAmount = cardanofw.DfmToChainNativeTokenAmount(
			cardanofw.ChainIDNexus, initialFundInDfm)

		apex := cardanofw.SetupAndRunApexBridge(
			t, ctx,
			cardanofw.WithAPIKey(apiKey),
			cardanofw.WithUserCnt(userCnt),
			cardanofw.WithPrimeConfig(primeConfig),
			cardanofw.WithVectorConfig(vectorConfig),
			cardanofw.WithNexusConfig(nexusConfig),
		)

		defer require.True(t, apex.ApexBridgeProcessesRunning())

		// give time for oracles to submit hot wallet increment claims for initial fundings
		select {
		case <-ctx.Done():
			return
		case <-time.After(90 * time.Second):
		}

		var (
			defundReceiver          = apex.Users[userCnt-2]
			apexDefundAndFundAmount = big.NewInt(70)
			apexSendAmount          = big.NewInt(50)

			bridgingRequests = []*bridingRequest{
				{src: cardanofw.ChainIDPrime, dest: cardanofw.ChainIDVector, sender: apex.Users[0], amount: apexSendAmount, receiverIdx: 0},
				{src: cardanofw.ChainIDPrime, dest: cardanofw.ChainIDNexus, sender: apex.Users[1], amount: apexSendAmount, receiverIdx: 0},
				{src: cardanofw.ChainIDNexus, dest: cardanofw.ChainIDPrime, sender: apex.Users[0], amount: apexSendAmount, receiverIdx: 0},
			}

			receivers = map[uint]*cardanofw.TestApexUser{
				0: apex.Users[userCnt-1],
			}
		)

		require.True(t,
			cardanofw.ApexToDfm(apexSendAmount).Uint64()+feeAmountDfm < initialFundInDfm.Uint64())

		chainPrevAmounts, chainExpectedAmounts, chainReceivers,
			defundReceiversPrevAmount, defundReceiversExpectedAmount, defundReceivers :=
			createBridgingData(ctx, apex, bridgingRequests, receivers, defundReceiver, apexDefundAndFundAmount)

		defundWallets(t, ctx, apex, chains, defundReceiver, apexDefundAndFundAmount,
			defundReceiversPrevAmount, defundReceiversExpectedAmount, defundReceivers)

		bridgeTransactions(ctx, apex, bridgingRequests, receivers)

		fmt.Printf("Confirming that bridging requests will not be processed\n")

		errsPerChain := waitOnDestination(ctx, apex, chainPrevAmounts, chainExpectedAmounts, chainReceivers, 30, time.Second*10)
		for chain, err := range errsPerChain {
			require.Error(t, err)
			fmt.Printf("As intended, %v TXs on %v not yet arrived\n", chainExpectedAmounts[chain], chain)
		}

		fundWallets(t, ctx, apex, chains, apexDefundAndFundAmount)

		errsPerChain = waitOnDestination(ctx, apex, chainPrevAmounts, chainExpectedAmounts, chainReceivers, 200, time.Second*10)
		for chain, err := range errsPerChain {
			require.NoError(t, err)
			fmt.Printf("%v TXs on %v confirmed\n", chainExpectedAmounts[chain], chain)
		}
	})

	t.Run("Defund after bridging request is sent", func(t *testing.T) {
		ctx, cncl := context.WithCancel(context.Background())
		defer cncl()

		initialFundInDfm := cardanofw.ApexToDfm(big.NewInt(100))

		primeConfig, vectorConfig, nexusConfig := cardanofw.NewPrimeChainConfig(),
			cardanofw.NewVectorChainConfig(true), cardanofw.NewNexusChainConfig(true)
		primeConfig.FundAmount = cardanofw.DfmToChainNativeTokenAmount(
			cardanofw.ChainIDPrime, initialFundInDfm).Uint64()
		vectorConfig.FundAmount = cardanofw.DfmToChainNativeTokenAmount(
			cardanofw.ChainIDVector, initialFundInDfm).Uint64()
		nexusConfig.FundAmount = cardanofw.DfmToChainNativeTokenAmount(
			cardanofw.ChainIDNexus, initialFundInDfm)

		apex := cardanofw.SetupAndRunApexBridge(
			t, ctx,
			cardanofw.WithAPIKey(apiKey),
			cardanofw.WithUserCnt(userCnt),
			cardanofw.WithPrimeConfig(primeConfig),
			cardanofw.WithVectorConfig(vectorConfig),
			cardanofw.WithNexusConfig(nexusConfig),
		)

		defer require.True(t, apex.ApexBridgeProcessesRunning())

		// give time for oracles to submit hot wallet increment claims for initial fundings
		select {
		case <-ctx.Done():
			return
		case <-time.After(90 * time.Second):
		}

		var (
			defundReceiver          = apex.Users[userCnt-2]
			apexDefundAndFundAmount = big.NewInt(70)
			apexSendAmount          = big.NewInt(50)

			bridgingRequests = []*bridingRequest{
				{src: cardanofw.ChainIDPrime, dest: cardanofw.ChainIDVector, sender: apex.Users[0], amount: apexSendAmount, receiverIdx: 0},
				{src: cardanofw.ChainIDPrime, dest: cardanofw.ChainIDNexus, sender: apex.Users[1], amount: apexSendAmount, receiverIdx: 0},
				{src: cardanofw.ChainIDNexus, dest: cardanofw.ChainIDPrime, sender: apex.Users[0], amount: big.NewInt(150), receiverIdx: 0},
			}

			receivers = map[uint]*cardanofw.TestApexUser{
				0: apex.Users[userCnt-1],
			}
		)

		require.True(t,
			cardanofw.ApexToDfm(apexSendAmount).Uint64()+feeAmountDfm < initialFundInDfm.Uint64())

		chainPrevAmounts, chainExpectedAmounts, chainReceivers, _, _, _ :=
			createBridgingData(ctx, apex, bridgingRequests, receivers, defundReceiver, apexDefundAndFundAmount)

		for _, request := range bridgingRequests {
			bridgeTransactions(ctx, apex, []*bridingRequest{request}, receivers)

			require.NoError(t, apex.DefundHotWallet(
				request.dest, defundReceiver.GetAddress(request.dest), cardanofw.ApexToDfm(apexDefundAndFundAmount)))
		}

		fmt.Printf("Confirming that bridging requests will not be processed\n")

		errsPerChain := waitOnDestination(ctx, apex, chainPrevAmounts, chainExpectedAmounts, chainReceivers, 30, time.Second*10)
		for chainKey, err := range errsPerChain {
			require.Error(t, err)
			fmt.Printf("As intended, %v TX on %v not yet arrived\n", chainExpectedAmounts[chainKey], chainKey.chain)
		}

		fundWallets(t, ctx, apex, chains, apexDefundAndFundAmount)

		errsPerChain = waitOnDestination(ctx, apex, chainPrevAmounts, chainExpectedAmounts, chainReceivers, 200, time.Second*10)
		for chainKey, err := range errsPerChain {
			require.NoError(t, err)
			fmt.Printf("%v TX on %v confirmed\n", chainExpectedAmounts[chainKey], chainKey.chain)
		}
	})
}

func TestE2E_ApexBridge_ValidScenarios_BigTests_AllDirections(t *testing.T) {
	if !cardanofw.IsEnvVarTrue("RUN_E2E_BIG_TESTS") {
		t.Skip()
	}

	const (
		apiKey  = "test_api_key"
		userCnt = 2010 // max 1000 parallel instances, userCnot >= 2 * instances + 1
	)

	ctx, cncl := context.WithCancel(context.Background())
	defer cncl()

	primeConfig, vectorConfig, nexusConfig := cardanofw.NewPrimeChainConfig(), cardanofw.NewVectorChainConfig(true), cardanofw.NewNexusChainConfig(true)
	primeConfig.PremineAmount = 30_000_000_000
	vectorConfig.PremineAmount = 30_000_000_000
	nexusConfig.PremineAmount = ethgo.Ether(30_000_000_000)

	apex := cardanofw.SetupAndRunApexBridge(
		t, ctx,
		cardanofw.WithAPIKey(apiKey),
		cardanofw.WithUserCnt(userCnt),
		cardanofw.WithPrimeConfig(primeConfig),
		cardanofw.WithVectorConfig(vectorConfig),
		cardanofw.WithNexusConfig(nexusConfig),
	)

	defer require.True(t, apex.ApexBridgeProcessesRunning())

	user := apex.Users[userCnt-1]

	fmt.Println("prime user addr: ", user.PrimeAddress)
	fmt.Println("vector user addr: ", user.VectorAddress)
	fmt.Println("prime multisig addr: ", apex.PrimeInfo.MultisigAddr)
	fmt.Println("prime fee addr: ", apex.PrimeInfo.FeeAddr)
	fmt.Println("vector multisig addr: ", apex.VectorInfo.MultisigAddr)
	fmt.Println("vector fee addr: ", apex.VectorInfo.FeeAddr)

	t.Run("Both directions 1000x 60min 90%", func(t *testing.T) {
		const (
			instances     = 1000
			maxWaitTime   = 3600
			successChance = 90 // 90%

			// wait for tx timeout
			numRetries = 500
			waitTime   = time.Second * 10
		)

		sendAmount := new(big.Int).SetInt64(1_000_000)

		bridgingRequests := []struct {
			src            cardanofw.ChainID
			dest           cardanofw.ChainID
			firstSenderIdx int
		}{
			{src: cardanofw.ChainIDPrime, dest: cardanofw.ChainIDVector, firstSenderIdx: 0},
			{src: cardanofw.ChainIDPrime, dest: cardanofw.ChainIDNexus, firstSenderIdx: instances},
			{src: cardanofw.ChainIDVector, dest: cardanofw.ChainIDPrime, firstSenderIdx: 0},
			{src: cardanofw.ChainIDNexus, dest: cardanofw.ChainIDPrime, firstSenderIdx: 0},
		}

		seed := rand.Int63n(1_000_000_000)
		r := rand.New(rand.NewSource(seed)) // New seeded random number generator

		fmt.Printf("Test seed: %v\n", seed)

		fmt.Printf("Sending %v transactions in %v seconds\n", instances*len(bridgingRequests), maxWaitTime)

		prevAmounts := make(map[cardanofw.ChainID]*big.Int)
		expectedAmounts := make(map[cardanofw.ChainID]*big.Int)

		var wg sync.WaitGroup

		for j, br := range bridgingRequests {
			var err error

			succeededCount := int64(0)

			if _, ok := prevAmounts[br.dest]; !ok {
				prevAmounts[br.dest], err = apex.GetBalance(ctx, user, br.dest)
				require.NoError(t, err)

				expectedAmounts[br.dest] = new(big.Int).Set(prevAmounts[br.dest])
			}

			for i := 0; i < instances; i++ {
				success := successChance > r.Intn(100)
				if success {
					succeededCount++
				}

				wg.Add(1)

				go func(idx int, brIdx int, src, dest cardanofw.ChainID, valid bool) {
					defer wg.Done()

					if valid {
						time.Sleep(time.Second * time.Duration(r.Intn(maxWaitTime)))

						_, err := apex.SubmitBridgingRequest(ctx, src, dest, apex.Users[idx], sendAmount, user)
						require.NoError(t, err)
					} else if src != cardanofw.ChainIDNexus {
						submitInvalidSendAmountTransaction(t, ctx, apex, src, dest, apex.Users[idx], sendAmount, user.GetAddress(dest))
					}
				}(br.firstSenderIdx+i, j, br.src, br.dest, success)
			}

			totalSent := new(big.Int).Mul(sendAmount, big.NewInt(succeededCount))
			expectedAmounts[br.dest].Add(expectedAmounts[br.dest], totalSent)
		}

		wg.Wait()

		fmt.Printf("All tx sent, waiting for confirmation.\n")

		for _, destChain := range []cardanofw.ChainID{cardanofw.ChainIDPrime, cardanofw.ChainIDVector, cardanofw.ChainIDNexus} {
			wg.Add(1)

			go func(dest string) {
				defer wg.Done()

				succeededCount := new(big.Int).Sub(expectedAmounts[dest], prevAmounts[dest]).Uint64() / sendAmount.Uint64()

				fmt.Printf("Waiting for %+v TXs on %s, prevAmount: %v, expectedAmount: %v\n",
					succeededCount, dest, prevAmounts[dest], expectedAmounts[dest])

				err := apex.WaitForExactAmount(ctx, user, dest, expectedAmounts[dest], numRetries, waitTime)
				require.NoError(t, err)

				fmt.Printf("TXs on %s confirmed\n", dest)
			}(destChain)
		}

		wg.Wait()
	})
}

type chainStageKey struct {
	chain    string
	receiver uint
}

func waitOnDestination(
	ctx context.Context, apex *cardanofw.ApexSystem,
	chainPrevAmounts map[chainStageKey]*big.Int, chainExpectedAmounts map[chainStageKey]*big.Int,
	chainReceivers map[chainStageKey]*cardanofw.TestApexUser, numRetries int, waitTime time.Duration,
) map[chainStageKey]error {
	var (
		wg           sync.WaitGroup
		errsPerChain = make(map[chainStageKey]error, len(chainPrevAmounts))
		mu           sync.Mutex

		err error
	)

	for chainKey, prevAmount := range chainPrevAmounts {
		wg.Add(1)

		go func() {
			defer wg.Done()

			fmt.Printf("Waiting for %v Amount on %v\n", chainExpectedAmounts[chainKey], chainKey.chain)

			expectedAmount := new(big.Int).Set(chainExpectedAmounts[chainKey])
			expectedAmount.Add(expectedAmount, prevAmount)

			err = apex.WaitForExactAmount(
				ctx, chainReceivers[chainKey], chainKey.chain, expectedAmount, numRetries, waitTime)

			mu.Lock()
			defer mu.Unlock()

			errsPerChain[chainKey] = err
		}()
	}

	wg.Wait()

	return errsPerChain
}

func fundWallets(
	t *testing.T, ctx context.Context, apex *cardanofw.ApexSystem, chains []string,
	fundAmountApex *big.Int,
) {
	t.Helper()

	fmt.Printf("Funding hot wallets\n")

	for _, chain := range chains {
		require.NoError(t,
			apex.FundChainHotWallet(ctx, chain, cardanofw.ApexToDfm(fundAmountApex)),
		)
	}

	fmt.Printf("Hot wallets have been funded\n")
}

func defundWallets(
	t *testing.T, ctx context.Context, apex *cardanofw.ApexSystem, chains []string,
	defundReceiver *cardanofw.TestApexUser, defundAmountApex *big.Int,
	defundReceiverPrevAmounts map[chainStageKey]*big.Int, defundReceiverExpectedAmounts map[chainStageKey]*big.Int,
	defundReceivers map[chainStageKey]*cardanofw.TestApexUser,
) {
	t.Helper()

	fmt.Printf("Defunding hot wallets\n")

	defundAmount := cardanofw.ApexToDfm(defundAmountApex)

	for _, chain := range chains {
		require.NoError(t,
			apex.DefundHotWallet(chain, defundReceiver.GetAddress(chain), defundAmount))
	}

	errsPerChain := waitOnDestination(ctx, apex,
		defundReceiverPrevAmounts, defundReceiverExpectedAmounts, defundReceivers,
		300, time.Second*10)
	for chain, err := range errsPerChain {
		require.NoError(t, err)
		fmt.Printf("Defund on %v confirmed\n", chain)
	}
}

func PrimeToVectorSequentialAndParallelWithMaxReceivers(
	t *testing.T, ctx context.Context, apex *cardanofw.ApexSystem, sequentialInstances, parallelInstances int, options ...e2ehelper.ExecuteBridgingOption,
) {
	t.Helper()

	const (
		receivers  = 4
		sendAmount = uint64(1_000_000)
	)

	e2ehelper.ExecuteBridging(
		t, ctx, apex, sequentialInstances,
		apex.Users[:parallelInstances],
		apex.Users[:receivers],
		[]string{cardanofw.ChainIDPrime},
		map[string][]string{
			cardanofw.ChainIDPrime: {cardanofw.ChainIDVector},
		}, new(big.Int).SetUint64(sendAmount),
		options...)
}

func PrimeVectorBothDirectionsSequentialAndParallel(
	t *testing.T, ctx context.Context, apex *cardanofw.ApexSystem,
	receiverUser *cardanofw.TestApexUser, sequentialInstances, parallelInstances int, options ...e2ehelper.ExecuteBridgingOption,
) {
	t.Helper()

	const (
		sendAmount = uint64(1_000_000)
	)

	options = append(options, e2ehelper.WithWaitForUnexpectedBridges(true))

	e2ehelper.ExecuteBridging(
		t, ctx, apex, sequentialInstances,
		apex.Users[:parallelInstances],
		[]*cardanofw.TestApexUser{receiverUser},
		[]string{cardanofw.ChainIDPrime, cardanofw.ChainIDVector},
		map[string][]string{
			cardanofw.ChainIDPrime:  {cardanofw.ChainIDVector},
			cardanofw.ChainIDVector: {cardanofw.ChainIDPrime},
		}, new(big.Int).SetUint64(sendAmount),
		options...)
}

func PrimeToVectorInvalidMetadataSlicedOff(
	t *testing.T, ctx context.Context, apex *cardanofw.ApexSystem, user *cardanofw.TestApexUser,
) {
	t.Helper()

	sendAmount := uint64(1_000_000)
	feeAmount := uint64(1_100_000)

	receivers := []sendtx.BridgingTxReceiver{
		{
			Addr:   user.GetAddress(cardanofw.ChainIDVector),
			Amount: sendAmount,
		},
	}

	metadata, err := apex.GetChainMust(t, cardanofw.ChainIDPrime).CreateMetadata(
		user.GetAddress(cardanofw.ChainIDPrime), cardanofw.ChainIDVector,
		receivers, sendAmount)
	require.NoError(t, err)

	// Send only half bytes of metadata making it invalid
	metadata = metadata[0 : len(metadata)/2]

	txHash, err := apex.SubmitTx(
		ctx, cardanofw.ChainIDPrime, user,
		apex.PrimeInfo.MultisigAddr, new(big.Int).SetUint64(sendAmount+feeAmount), nil, metadata)
	require.Error(t, err)

	fmt.Printf("Tx sent. hash: %s\n", txHash)
}

func sendWithoutWaitInvalidMetadataWrongType(
	t *testing.T, ctx context.Context, apex *cardanofw.ApexSystem, sender, receiver *cardanofw.TestApexUser,
	originChainID, destinationChainID string, sendAmount, feeAmount uint64,
) error {
	t.Helper()

	receivers := []sendtx.BridgingTxReceiver{
		{
			Addr:   receiver.GetAddress(destinationChainID),
			Amount: sendAmount,
		},
	}

	metadata, feeAmount := createMetadata(t, ctx, apex, originChainID, destinationChainID, feeAmount,
		sender, receivers)
	metadata = bytes.Replace(metadata, []byte("bridge"), []byte("xxxxx"), 1)

	beforeSendingAmountDfm, err := apex.GetBalance(ctx, sender, originChainID)
	if err != nil {
		return err
	}

	multisigAddress := apex.GetChainMust(t, originChainID).GetHotWalletAddress()

	txHash, err := apex.SubmitTx(ctx, originChainID, sender, multisigAddress, new(big.Int).SetUint64(sendAmount+feeAmount), nil,
		metadata)
	if err != nil {
		return err
	}

	lowerBoundaryDfm := new(big.Int).Sub(beforeSendingAmountDfm, new(big.Int).SetUint64(sendAmount+feeAmount))

	fmt.Printf("Tx sent. hash: %s, lowerBoundaryDfm: %d, higherBoundaryDfm: %d\n", txHash, lowerBoundaryDfm, beforeSendingAmountDfm)

	return nil
}

func submitInvalidSendAmountTransaction(
	t *testing.T, ctx context.Context, apex *cardanofw.ApexSystem, src, dest cardanofw.ChainID, senderUser *cardanofw.TestApexUser, sendAmount *big.Int,
	receiverUserAddr string,
) {
	t.Helper()

	feeAmount := big.NewInt(1_100_000)

	srcTestChain := apex.GetChainMust(t, src)

	bridgingRequestMetadata, err := srcTestChain.CreateMetadata(
		senderUser.GetAddress(src), dest, []sendtx.BridgingTxReceiver{
			{
				Addr:   receiverUserAddr,
				Amount: sendAmount.Uint64() * 10,
			},
		}, feeAmount.Uint64())
	require.NoError(t, err)

	txHash, err := apex.SubmitTx(
		ctx, src, senderUser, srcTestChain.GetHotWalletAddress(),
		new(big.Int).Add(sendAmount, feeAmount), nil, bridgingRequestMetadata)
	require.NoError(t, err)

	fmt.Printf("Tx sent. hash: %s\n", txHash)
}

func TestE2E_ApexBridge_UTxOConsolidation(t *testing.T) {
	if cardanofw.ShouldSkipE2RRedundantTests() {
		t.Skip()
	}

	const (
		fundUtxoCount   = 63
		maxFeeUtxoCount = 4
		maxUtxoCount    = 50
	)

	ctx, cncl := context.WithCancel(context.Background())
	defer cncl()

	vectorConfig := cardanofw.NewVectorChainConfig(true)
	vectorConfig.FundUTxOCount = fundUtxoCount
	vectorConfig.FundAmount = cardanofw.MinUTxODefaultValue * fundUtxoCount
	vectorConfig.InitialHotWalletAmount = new(big.Int).SetUint64(vectorConfig.FundAmount)
	sendAmount := vectorConfig.FundAmount - cardanofw.MinUTxODefaultValue*3

	// adding indexer because there are many funding transactions
	vectorConfig.UseIndexer = true

	var (
		initialUtxos []map[string]any
		tipData      infrawallet.QueryTipData
		lock         sync.Mutex
	)

	apex := cardanofw.SetupAndRunApexBridge(
		t, ctx,
		cardanofw.WithUserCnt(1),
		cardanofw.WithVectorConfig(vectorConfig),
		cardanofw.WithCustomConfigHandlers(func(a *cardanofw.ApexSystem, mp map[string]any) {
			t.Helper()

			lock.Lock()
			defer lock.Unlock()

			// retrieve only once for all validators
			if len(initialUtxos) == 0 {
				initialUtxos, tipData = getInitialUtxosAndTip(
					t, ctx, a.VectorInfo, a.VectorInfo.MultisigAddr, a.VectorInfo.FeeAddr)
			}

			// Vector indexer should start after multisig funding is done
			vcCfg := cardanofw.GetMapFromInterfaceKey(mp, "cardanoChains", cardanofw.ChainIDVector)
			vcCfg["startBlockHash"] = tipData.Hash
			vcCfg["startSlot"] = tipData.Slot
			vcCfg["initialUtxos"] = initialUtxos
			vcCfg["maxFeeUtxoCount"] = maxFeeUtxoCount
			vcCfg["maxUtxoCount"] = maxUtxoCount
		}, nil),
	)

	defer require.True(t, apex.ApexBridgeProcessesRunning())

	txRelayer, err := txrelayer.NewTxRelayer(txrelayer.WithClient(apex.BridgeCluster.Servers[0].JSONRPC()))
	require.NoError(t, err)

	txProviderVector, err := apex.VectorInfo.GetTxProvider()
	require.NoError(t, err)

	getLastConfirmedBatchID := func(chainID string) uint64 {
		input, err := contractsapi.ApexBridgeContracts.SignedBatches.Abi.GetMethod("getConfirmedBatchId").
			Encode([]any{cardanofw.ChainIDToInt(chainID)})
		require.NoError(t, err)

		response, err := txRelayer.Call(types.ZeroAddress, contracts.SignedBatches, input)
		require.NoError(t, err)

		val, err := common.ParseUint64orHex(&response)
		require.NoError(t, err)

		return val
	}

	require.Equal(t, uint64(0), getLastConfirmedBatchID(cardanofw.ChainIDVector))

	utxos, err := infracommon.ExecuteWithRetry(
		ctx, func(ctx context.Context) ([]infrawallet.Utxo, error) {
			return txProviderVector.GetUtxos(ctx, apex.VectorInfo.MultisigAddr)
		},
	)
	require.NoError(t, err)

	require.Len(t, utxos, vectorConfig.FundUTxOCount)

	e2ehelper.ExecuteSingleBridging(
		t, ctx, apex, apex.Users[0], apex.Users[0],
		cardanofw.ChainIDPrime, cardanofw.ChainIDVector, new(big.Int).SetUint64(sendAmount))

	require.Equal(t, uint64(2), getLastConfirmedBatchID(cardanofw.ChainIDVector))

	utxos, err = txProviderVector.GetUtxos(ctx, apex.VectorInfo.MultisigAddr)
	require.NoError(t, err)

	require.Len(t, utxos, 1)
}

func TestE2E_ApexBridge_UTxOConsolidationWithBothDirections(t *testing.T) {
	if cardanofw.ShouldSkipE2RRedundantTests() {
		t.Skip()
	}

	const (
		batchTypeConsolidation        = uint8(1)
		fundUtxoCount                 = 8
		maxFeeUtxoCount               = 1
		maxUtxoCount                  = 4
		sequentialInstances           = 3
		parallelInstances             = 6
		minimumExpectedConsolidations = uint64(3)
		pullTimeBatchInfo             = time.Second * 10
	)

	ctx, cncl := context.WithCancel(context.Background())
	defer cncl()

	primeConfig, vectorConfig := cardanofw.NewPrimeChainConfig(), cardanofw.NewVectorChainConfig(true)
	vectorConfig.FundUTxOCount = fundUtxoCount
	vectorConfig.FundAmount = cardanofw.MinUTxODefaultValue * parallelInstances * sequentialInstances
	vectorConfig.InitialHotWalletAmount = new(big.Int).SetUint64(vectorConfig.FundAmount)
	vectorConfig.UseIndexer = true
	primeConfig.FundUTxOCount = fundUtxoCount
	primeConfig.FundAmount = cardanofw.MinUTxODefaultValue * parallelInstances * sequentialInstances
	primeConfig.InitialHotWalletAmount = new(big.Int).SetUint64(primeConfig.FundAmount)
	primeConfig.UseIndexer = true
	sendAmount := cardanofw.MinUTxODefaultValue

	var (
		initialUtxosVector, initialUtxosPrime []map[string]any
		tipDataVector, tipDataPrime           infrawallet.QueryTipData
		lock                                  sync.Mutex
		lastBatchID                           = map[string]uint64{}
		cntConsolidationBatches               = map[string]uint64{}
	)

	apex := cardanofw.SetupAndRunApexBridge(
		t, ctx,
		cardanofw.WithUserCnt(parallelInstances+1),
		cardanofw.WithVectorConfig(vectorConfig),
		cardanofw.WithPrimeConfig(primeConfig),
		cardanofw.WithCustomConfigHandlers(func(a *cardanofw.ApexSystem, mp map[string]any) {
			t.Helper()

			lock.Lock()
			defer lock.Unlock()

			// retrieve only once for all validators
			if len(initialUtxosVector) == 0 {
				initialUtxosVector, tipDataVector = getInitialUtxosAndTip(
					t, ctx, a.VectorInfo, a.VectorInfo.MultisigAddr, a.VectorInfo.FeeAddr)
				initialUtxosPrime, tipDataPrime = getInitialUtxosAndTip(
					t, ctx, a.PrimeInfo, a.PrimeInfo.MultisigAddr, a.PrimeInfo.FeeAddr)
			}

			// Both chains indexers should start after multisig funding is done
			vcCfg := cardanofw.GetMapFromInterfaceKey(mp, "cardanoChains", cardanofw.ChainIDVector)
			vcCfg["startBlockHash"] = tipDataVector.Hash
			vcCfg["startSlot"] = tipDataVector.Slot
			vcCfg["initialUtxos"] = initialUtxosVector
			vcCfg["maxFeeUtxoCount"] = maxFeeUtxoCount
			vcCfg["maxUtxoCount"] = maxUtxoCount
			vcCfg = cardanofw.GetMapFromInterfaceKey(mp, "cardanoChains", cardanofw.ChainIDPrime)
			vcCfg["startBlockHash"] = tipDataPrime.Hash
			vcCfg["startSlot"] = tipDataPrime.Slot
			vcCfg["initialUtxos"] = initialUtxosPrime
			vcCfg["maxFeeUtxoCount"] = maxFeeUtxoCount
			vcCfg["maxUtxoCount"] = maxUtxoCount
		}, nil),
	)

	defer require.True(t, apex.ApexBridgeProcessesRunning())

	txRelayer, err := txrelayer.NewTxRelayer(txrelayer.WithClient(apex.BridgeCluster.Servers[0].JSONRPC()))
	require.NoError(t, err)

	getConfirmedBatchFn := contractsapi.ApexBridgeContracts.SignedBatches.Abi.GetMethod("getConfirmedBatch")

	for _, chainID := range []string{cardanofw.ChainIDPrime, cardanofw.ChainIDVector} {
		go func(chainID string) {
			for {
				select {
				case <-time.After(pullTimeBatchInfo):
					input, err := getConfirmedBatchFn.Encode([]any{cardanofw.ChainIDToInt(chainID)})
					require.NoError(t, err)

					response, err := txRelayer.Call(types.ZeroAddress, contracts.SignedBatches, input)
					if err != nil {
						return // we assume this error is because the bridge is stopped already
					}

					bytes, err := hex.DecodeString(strings.TrimPrefix(response, "0x"))
					require.NoError(t, err)

					decoded, err := getConfirmedBatchFn.Outputs.Decode(bytes)
					require.NoError(t, err)

					batchInfo := decoded.(map[string]any)["_batch"].(map[string]any)
					id := batchInfo["id"].(uint64)
					batchType := batchInfo["batchType"].(uint8)

					lock.Lock()

					if lastBatchID[chainID] != id {
						if batchType == batchTypeConsolidation {
							cntConsolidationBatches[chainID]++
						}

						lastBatchID[chainID] = id
					}

					lock.Unlock()
				case <-ctx.Done():
					return
				}
			}
		}(chainID)
	}

	e2ehelper.ExecuteBridging(
		t, ctx, apex, sequentialInstances,
		apex.Users[:parallelInstances],
		[]*cardanofw.TestApexUser{apex.Users[parallelInstances]},
		[]string{cardanofw.ChainIDPrime, cardanofw.ChainIDVector},
		map[string][]string{
			cardanofw.ChainIDPrime:  {cardanofw.ChainIDVector},
			cardanofw.ChainIDVector: {cardanofw.ChainIDPrime},
		}, new(big.Int).SetUint64(sendAmount),
		e2ehelper.WithWaitForUnexpectedBridges(true),
		e2ehelper.WithTimeoutConfig(e2ehelper.NewTimeoutConfig(
			e2ehelper.WithBridgingNumRetries(200),
			e2ehelper.WithBridgingRetryWaitTime(10*time.Second),
		)))

	assert.GreaterOrEqual(t, cntConsolidationBatches[cardanofw.ChainIDPrime], minimumExpectedConsolidations)
	assert.GreaterOrEqual(t, cntConsolidationBatches[cardanofw.ChainIDVector], minimumExpectedConsolidations)
}

func getInitialUtxosAndTip(
	t *testing.T, ctx context.Context, chainInfo cardanofw.CardanoChainInfo, multisigAddr, feeAddr string,
) ([]map[string]any, infrawallet.QueryTipData) {
	t.Helper()

	txProvider, err := chainInfo.GetTxProvider()
	require.NoError(t, err)

	multisigUtxos, err := infracommon.ExecuteWithRetry(
		ctx, func(ctx context.Context) ([]infrawallet.Utxo, error) {
			return txProvider.GetUtxos(ctx, multisigAddr)
		},
	)
	require.NoError(t, err)

	feeUtxos, err := infracommon.ExecuteWithRetry(
		ctx, func(ctx context.Context) ([]infrawallet.Utxo, error) {
			return txProvider.GetUtxos(ctx, feeAddr)
		},
	)
	require.NoError(t, err)

	tipData, err := infracommon.ExecuteWithRetry(
		ctx, func(ctx context.Context) (infrawallet.QueryTipData, error) {
			return txProvider.GetTip(ctx)
		},
	)
	require.NoError(t, err)

	initialUtxos := make([]map[string]any, 0, len(multisigUtxos)+len(feeUtxos))

	utxoToMap := func(utxo infrawallet.Utxo, addr string) map[string]any {
		bytes, _ := hex.DecodeString(utxo.Hash)

		return map[string]any{
			"id":      [32]byte(bytes),
			"index":   utxo.Index,
			"address": addr,
			"amount":  utxo.Amount,
			"slot":    tipData.Slot,
		}
	}

	for _, utxo := range multisigUtxos {
		initialUtxos = append(initialUtxos, utxoToMap(utxo, multisigAddr))
	}

	for _, utxo := range feeUtxos {
		initialUtxos = append(initialUtxos, utxoToMap(utxo, feeAddr))
	}

	return initialUtxos, tipData
}

func waitForTestResult(t *testing.T, ctx context.Context, apex *cardanofw.ApexSystem, user *cardanofw.TestApexUser, txHash string,
	beforeSendingAmountDfm *big.Int, sentAmount uint64, refundEnabled bool,
) {
	t.Helper()

	if refundEnabled {
		lowerBoundaryDfm := new(big.Int).Sub(beforeSendingAmountDfm, new(big.Int).SetUint64(sentAmount))

		fmt.Printf("Tx sent. hash: %s, lowerBoundaryDfm: %d, higherBoundaryDfm: %d\n", txHash, lowerBoundaryDfm, beforeSendingAmountDfm)

		err := apex.WaitForAmountInRange(ctx, user, cardanofw.ChainIDPrime, lowerBoundaryDfm, beforeSendingAmountDfm,
			50, time.Second*30)
		require.NoError(t, err)
	} else {
		cardanofw.WaitForInvalidState(t, ctx, apex, cardanofw.ChainIDPrime, txHash, apex.Config.APIKey, 0)
	}
}

// TestE2E_ApexBridge_MetadataEnvelopes bridges the same prime to vector request three
// ways, changing only what sits around the metadata in auxiliary_data.
//
// Babbage accepts three auxiliary_data encodings and the transaction builder picks:
//
//	metadata                                                        ; shelley
//	[ metadata, [* native_script] ]                                 ; shelley-ma
//	#6.259({ ?0: metadata, ?1: [* native_script], ?2: .., ?3: .. }) ; alonzo and later
//
// All of them must bridge through identically.
func TestE2E_ApexBridge_MetadataEnvelopes(t *testing.T) {
	if cardanofw.ShouldSkipE2RRedundantTests() {
		t.Skip()
	}

	const (
		apiKey  = "test_api_key"
		userCnt = 5

		maxWaitTimeSec = 600
		retryDelaySec  = 5

		bridgingFee = uint64(1_000_010)

		// past any nesting cap a decoder is likely to carry, and far below the ~16kB
		// a transaction may not exceed, which is the only bound the protocol has
		nestingDepth = 400
	)

	ctx, cncl := context.WithCancel(context.Background())
	defer cncl()

	apex := cardanofw.SetupAndRunApexBridge(
		t, ctx,
		cardanofw.WithAPIKey(apiKey),
		cardanofw.WithUserCnt(userCnt),
		cardanofw.WithPrimeConfig(cardanofw.NewPrimeChainConfig()),
		cardanofw.WithVectorConfig(cardanofw.NewVectorChainConfig(true)),
	)

	defer require.True(t, apex.ApexBridgeProcessesRunning())

	user := apex.Users[0]

	primeTestConfig := newTestConfig(t, apex.Config.PrimeConfig, &apex.PrimeInfo, cardanofw.ChainIDVector, bridgingFee)

	t.Run("1. alonzo envelope", func(t *testing.T) {
		// the baseline: what cardano-cli builds on its own. Asserted rather than assumed,
		// so the cases below are known to differ only in the envelope.
		executeBridgingWithAuxDataVariant(t, ctx, apex, primeTestConfig, user,
			maxWaitTimeSec, retryDelaySec, nil,
			func(txRaw []byte) ([]byte, error) {
				auxData, err := cardanofw.TxAuxiliaryData(txRaw)
				if err != nil {
					return nil, err
				}

				if name := cardanofw.AuxiliaryDataEnvelopeName(auxData); name != "alonzo" {
					return nil, fmt.Errorf("expected cardano-cli to build the alonzo envelope, got %s", name)
				}

				return txRaw, nil
			})
	})

	t.Run("2. shelley-ma envelope", func(t *testing.T) {
		// [ metadata, [] ] - the same metadata map, wrapped the way a builder that is not
		// cardano-cli may wrap it
		executeBridgingWithAuxDataVariant(t, ctx, apex, primeTestConfig, user,
			maxWaitTimeSec, retryDelaySec, nil,
			func(txRaw []byte) ([]byte, error) {
				return cardanofw.RewriteTxAuxiliaryDataToShelleyMA(txRaw, nil)
			})
	})

	t.Run("3. deeply nested metadatum under an unrelated label", func(t *testing.T) {
		// no rewriting here - cardano-cli builds this one itself from the metadata json,
		// so it is what an ordinary sender can attach to a bridging request today
		executeBridgingWithAuxDataVariant(t, ctx, apex, primeTestConfig, user,
			maxWaitTimeSec, retryDelaySec,
			func(metadataJSON []byte) ([]byte, error) {
				return cardanofw.AddNestedMetadatumLabel(metadataJSON, 2, nestingDepth)
			}, nil)
	})
}

// TestE2E_ApexBridge_Phase2InvalidTxs sends the bridging addresses of prime and vector
// transactions whose plutus script fails phase-2 validation, carrying every kind of
// metadata the oracle routes somewhere.
//
// Such a transaction is on chain - the ledger collects its collateral - but its inputs
// stay unspent and the outputs it declares never exist. Read like any other transaction
// it is a deposit nobody made: depending on its metadata the bridge would pay it out on
// the destination, refund it to its sender, credit it to the hot wallet, or spend its
// outputs in a batch. The bridge must act as if it had never been sent.
//
// Afterwards each source chain sends the same transaction with a policy that succeeds,
// which must bridge normally. That shows the failed transactions differ from a valid
// request in their script alone and, coming after all of them, that the oracle has
// processed past them by the time the checks run.
func TestE2E_ApexBridge_Phase2InvalidTxs(t *testing.T) {
	if cardanofw.ShouldSkipE2RRedundantTests() {
		t.Skip()
	}

	const (
		apiKey  = "test_api_key"
		userCnt = 4

		maxWaitTimeSec = 600
		retryDelaySec  = 5
	)

	ctx, cncl := context.WithCancel(context.Background())
	defer cncl()

	apex := cardanofw.SetupAndRunApexBridge(
		t, ctx,
		cardanofw.WithAPIKey(apiKey),
		// every validator indexes the chains on its own, so every one of them is checked
		cardanofw.WithAPIValidatorID(-1),
		cardanofw.WithUserCnt(userCnt),
		cardanofw.WithPrimeConfig(cardanofw.NewPrimeChainConfig()),
		cardanofw.WithVectorConfig(cardanofw.NewVectorChainConfig(true)),
		cardanofw.WithCustomConfigHandlers(func(_ *cardanofw.ApexSystem, mp map[string]interface{}) {
			// on by default, set anyway: refunds are where a misread failed tx pays its own sender
			mp["refundEnabled"] = true
		}, nil),
	)

	defer require.True(t, apex.ApexBridgeProcessesRunning())

	attacker, victim, controlSender, controlReceiver := apex.Users[0], apex.Users[1], apex.Users[2], apex.Users[3]

	sources := []*testConfig{
		newTestConfig(t, apex.Config.PrimeConfig, &apex.PrimeInfo, cardanofw.ChainIDVector,
			apex.Config.PrimeConfig.MinBridgingFee),
		newTestConfig(t, apex.Config.VectorConfig, &apex.VectorInfo, cardanofw.ChainIDPrime,
			apex.Config.VectorConfig.MinBridgingFee),
	}

	executePhase2InvalidTxs(t, ctx, apex, sources, attacker, victim, controlSender, controlReceiver,
		maxWaitTimeSec, retryDelaySec)
}
