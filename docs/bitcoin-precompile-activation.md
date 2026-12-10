# Bitcoin signature verification precompile (0x2080): activation

The precompile at `0x2080` is gated by the chain fork `bitcoinPrecompile`
(`chain.BitcoinPrecompile`).

- Before the fork's block the address behaves exactly as on a binary without the precompile: a
  call runs no code and succeeds with empty output, and the address is cold in the EIP-2929
  access list, so the gas of every transaction is the same as with the old binary.
- From the fork's block the address is a precompile (warm, 30,000 gas and up, see
  `state/runtime/precompiled/bitcoin_verify_signature_precompile.go`).

## New chains

`blade genesis` writes every fork of `chain.AllForksEnabled` into the genesis, each starting at
block 0. A new chain therefore has the precompile from its first block.

## Live networks

The fork is read from `params.forks` of the chain configuration (`genesis.json`) of each node,
not from the on-chain governance fork parameters. A genesis written before this binary has no
`bitcoinPrecompile` entry, and a fork that is not in the file is never active.

To activate it:

1. Choose a block `N` that is far enough ahead for every validator and RPC node to be upgraded.
2. On every node, add the fork to `params.forks` of the genesis file and restart the node with
   the new binary before block `N`:

   ```json
   "forks": {
     "...": { "block": 0 },
     "bitcoinPrecompile": { "block": 123456 }
   }
   ```

3. Do not register a Bitcoin chain (`Registration`) before block `N`: until then the contract's
   calls to `0x2080` see an empty account and return false.

A node that has the binary but not the entry keeps the old behaviour, so a validator that misses
the configuration change forks away from the others at block `N`. All validators must carry the
same value.
