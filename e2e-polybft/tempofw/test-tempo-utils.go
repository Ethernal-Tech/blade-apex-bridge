package tempofw

import (
	"context"
	"errors"
	"fmt"
	"path"
	"testing"
	"time"

	"github.com/0xPolygon/polygon-edge/helper/common"
	"github.com/0xPolygon/polygon-edge/jsonrpc"
	"github.com/0xPolygon/polygon-edge/types"
)

const (
	// DefaultBlockTime is the block time of the local node; Tempo mainnet produces a block every ~500 ms
	DefaultBlockTime = 500 * time.Millisecond

	// Decimals of every Tempo USD TIP-20 stablecoin
	Decimals = 6

	fundReceiptTimeout      = time.Minute
	fundReceiptPollInterval = 500 * time.Millisecond
)

var (
	// PathUSDAddress is the TIP-20 pathUSD, the default fee token and the bridge currency in e2e
	PathUSDAddress = types.StringToAddress("0x20c0000000000000000000000000000000000000")
	// OUSDAddress is the TIP-20 OUSD, the bridge currency on testnet and mainnet. Since the T13 upgrade
	// an account with neither a fee token preference nor enough pathUSD pays gas with it.
	OUSDAddress = types.StringToAddress("0x20c0000000000000000000006a37da5c996874be")
	// TIP20FactoryAddress creates new TIP-20 tokens
	TIP20FactoryAddress = types.StringToAddress("0x20Fc000000000000000000000000000000000000")
	// TIP403RegistryAddress holds the transfer and receive policies
	TIP403RegistryAddress = types.StringToAddress("0x403c000000000000000000000000000000000000")
)

// NewLogsDir creates the directory the node log of the test is written to
func NewLogsDir(t *testing.T) (string, error) {
	t.Helper()

	logsDir := path.Join("../..", fmt.Sprintf("e2e-logs-%d%s", time.Now().UTC().Unix(), "tempo"), t.Name())

	if err := common.CreateDirSafe(logsDir, 0755); err != nil {
		return "", err
	}

	return logsDir, nil
}

// FundAddress funds the address with every USD TIP-20 stablecoin of the local node
// (1_000_000_000 of each) through the tempo_fundAddress RPC and waits until the funding is mined
func FundAddress(ctx context.Context, rpcURL string, addr types.Address) error {
	client, err := jsonrpc.NewEthClient(rpcURL)
	if err != nil {
		return err
	}

	defer client.Close()

	var txHashes []types.Hash

	if err := client.EndpointCall("tempo_fundAddress", &txHashes, addr); err != nil {
		return fmt.Errorf("tempo_fundAddress %s: %w", addr, err)
	}

	for _, txHash := range txHashes {
		if err := waitForSuccess(ctx, client, txHash); err != nil {
			return fmt.Errorf("funding %s: %w", addr, err)
		}
	}

	return nil
}

func waitForSuccess(ctx context.Context, client *jsonrpc.EthClient, txHash types.Hash) error {
	ctx, cancel := context.WithTimeout(ctx, fundReceiptTimeout)
	defer cancel()

	for {
		receipt, err := client.GetTransactionReceipt(txHash)
		if err == nil && receipt != nil {
			if receipt.Status != uint64(types.ReceiptSuccess) {
				return fmt.Errorf("tx %s failed", txHash)
			}

			return nil
		}

		select {
		case <-ctx.Done():
			// err is the last receipt error, nil while the tx was only pending
			return errors.Join(fmt.Errorf("tx %s: %w", txHash, ctx.Err()), err)
		case <-time.After(fundReceiptPollInterval):
		}
	}
}
