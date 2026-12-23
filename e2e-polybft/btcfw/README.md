# btcfw: Bitcoin regtest for the e2e framework

`btcfw` is the Bitcoin analogue of `solanafw`. It starts a private `bitcoind -regtest` for one test
and gives the test the tools to drive it. The node, the wallets and the RPC client come from
`bitcoin-infrastructure/testutil/regtest`; the deposit builders and the provider come from
`bitcoin-infrastructure/sendtx` and `bitcoin-infrastructure/provider`.

| File | What it has |
| --- | --- |
| `test-bitcoin-utils.go` | `ResolveBitcoindBinary` (`BITCOIND_BINARY`, else `bitcoind` on `PATH`), `ResolveOrdBinary` (`ORD_BINARY`) |
| `test-bitcoin-node.go` | `StartNode`: free RPC port, temp data dir, 101 blocks of coinbase maturity, background miner (`generatetoaddress` every `MineInterval`), manual `Mine`/`MineTo`, `Fund`, `Send`, `Stop` |
| `test-bitcoin-mempool.go` | `FillMempool` adds high-fee transactions (it stops the miner first), `MempoolSize` |
| `test-bitcoin-wallet.go` | `Wallet`: a user key with a key-path Taproot address and PSBT signing |
| `test-bitcoin-addresses.go` | `DeriveBridgeScripts`: the bridging and the fee address from the validators' keys, as the batcher builds them |
| `test-ord-server.go` | placeholder of the `ord` launcher; `Start` returns `ErrOrdNotSupported` |

The chain itself (`ITestApexChain`) is `cardanofw.TestBitcoinChain`; `cardanofw.WithBitcoinConfig` and
the other `WithBitcoin*` options switch it on. Bitcoin is off by default.

## Run the Bitcoin e2e test locally

You need Bitcoin Core (29 or newer), the `apex-bridge` binary built from `apex-bridge` branch
`feat/btc-integration`, and everything the other Skyline tests need (Cardano node and Ogmios).

```bash
# apex-bridge from feat/btc-integration (not the one on PATH)
git -C ../apex-bridge worktree add /tmp/apex-bridge-btc origin/feat/btc-integration
(cd /tmp/apex-bridge-btc && go build -o /tmp/apex-bridge-btc/apex-bridge .)

# contracts with the Bitcoin chain type (the submodule is pinned to feat/btc-integration)
git submodule update --init apex-bridge-smartcontracts
(cd apex-bridge-smartcontracts && npm ci && npx hardhat compile)

go build -o artifacts/blade .
EDGE_BINARY=$PWD/artifacts/blade BLADE_BINARY=$PWD/artifacts/blade \
APEX_BRIDGE_BINARY=/tmp/apex-bridge-btc/apex-bridge \
BITCOIND_BINARY=/path/to/bitcoin/bin/bitcoind \
E2E_TESTS=true E2E_LOGS=true \
  go test -v -timeout=1h ./e2e-polybft/e2e/ -run '^Test_SkylineBitcoin_Framework$'
```

`make test-e2e-skyline-bitcoin` runs every `SkylineBitcoin_` test.

`Basics`, `Outages` and `StuckBatch` run their scenarios one after another on one system, because the start of a
system takes more than three minutes. One of them runs alone with `-run 'SkylineBitcoin_StuckBatch/Pinning'`.
After a scenario fails the others do not run. A new test that needs no other configuration is a scenario of one
of them; `e2e/skyline_bitcoin_groups_test.go` says what a scenario finds and must leave.

`AllDirections` and `InvalidPayouts` also start Solana, so they need the Solana CLI (`solana-test-validator`) like the
`SkylineSolana_` tests.

## Run them in CI

The `ApexBridge CI` workflow (`apex-ci.yml`) runs them through `e2e-skyline-bitcoin-test.yml`:

- on every PR into `feat/btc-integration` or `feat/skyline`, without the long tests
  (`SKIP_E2E_REDUNDANT_TESTS=true` skips `ValidScenarios`, `ForceFullBatch`, `AllDirections`,
  `Consolidation`, `InvalidScenarios`, `RefundTryLimit`, `InvalidPayouts`, `Reorg`,
  `FeePoolDepleted`, `Outages`, the scenario `LiquidityInvariant` of `Basics` and every scenario
  of `StuckBatch` but `CancelReplacesBoostedBatch`);
- on a push to `feat/skyline` and in the Skyline nightly, with the long tests;
- by hand, with `e2e_skyline_bitcoin_test` on. Untick `e2e_apex_skip_redundant_tests` for the long
  tests, and set `apex_bridge_ref` to an `apex-bridge` branch that has Bitcoin.

The bitcoind RPC password is random for each run, and the node is regtest-only and listens on the loopback interface only. The library passes it with `-rpcpassword`, so it shows on the bitcoind command line. The `bridging-configs` folders in `e2e-bridge-data-tmp-*` hold the node credentials while Bitcoin is switched on, so CI uploads that data (the validator, relayer and indexer logs and databases, artifact `e2e-skyline-bitcoin-data`) without them.

## Validator components and Bitcoin

Until AD-1278 wires the Bitcoin oracle, batcher and relayer into the validator components, Bitcoin
stays out of their config. `cardanofw.WithBitcoinInValidatorComponents(true)` is the one switch that
puts it in: the chain config (`generate-configs bitcoin-chain`), the BTC and wBTC directions and
tokens, wBTC on the other chains and the funding of the fee and relayer addresses. The number of
confirmations the oracle waits for is `cardanofw.WithBitcoinConfirmationBlockCount` (2 by default
here, 6 in production).
