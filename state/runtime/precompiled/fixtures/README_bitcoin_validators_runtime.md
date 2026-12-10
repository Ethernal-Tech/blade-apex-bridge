# bitcoin_validators_runtime.hex

Runtime bytecode (`deployedBytecode`) of `contracts/Validators.sol`, used by
`bitcoin_verify_signature_contract_test.go` to run `isBitcoinSignatureValid` and
`areBitcoinSignaturesValid` against the real 0x2080 precompile.

- Source: `Ethernal-Tech/apex-bridge-smartcontracts`, branch `feat/btc-integration`,
  commit `aefde26934f4d39d17798310ae33d5188edf7e46`.
- Compiler: solc 0.8.24 (hardhat `solidity.version`), `viaIR: true`, optimizer enabled with
  `runs: 150`, `evmVersion: paris` (see `hardhat.config.ts` of that commit).
- Regenerate, in a clean checkout of that commit (or a newer one when the contract changes):

  ```
  npm ci && npx hardhat compile
  node -e 'process.stdout.write(require("./artifacts/contracts/Validators.sol/Validators.json").deployedBytecode.slice(2) + "\n")' \
    > bitcoin_validators_runtime.hex
  ```

  Copy the file here and update the commit above. The contract has no library links, so the
  bytecode is usable as is.
