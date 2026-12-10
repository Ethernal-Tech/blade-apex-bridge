package precompiled

import (
	"bytes"
	"encoding/binary"
	"errors"

	"github.com/0xPolygon/polygon-edge/chain"
	"github.com/0xPolygon/polygon-edge/state/runtime"
	"github.com/0xPolygon/polygon-edge/types"
	bitcoinwallet "github.com/Ethernal-Tech/bitcoin-infrastructure/wallet"
)

// The gas constants below must match the call gas that Validators.isBitcoinSignatureValid passes
// (BITCOIN_PRECOMPILE_GAS_BASE, BITCOIN_PRECOMPILE_GAS_PER_SIG and BITCOIN_MAX_WITNESS_SIGS), or
// the call runs out of gas.
const (
	// BitcoinVerifySignatureBaseGas is the fixed part of the gas, and the whole gas of a
	// proof-of-possession check (isTx == false).
	BitcoinVerifySignatureBaseGas uint64 = 30_000
	// BitcoinVerifySignatureGasPerSignature is charged for every signature of a batch witness.
	BitcoinVerifySignatureGasPerSignature uint64 = 3_500
	// BitcoinVerifySignatureMaxWitnessSignatures is the most signatures one witness may carry.
	// run() rejects a witness with more, gas() charges the cap for it.
	BitcoinVerifySignatureMaxWitnessSignatures = bitcoinwallet.MaxWitnessSignatures
	// BitcoinVerifySignatureMaxGas is the gas of a witness at the cap: 310,000.
	BitcoinVerifySignatureMaxGas = BitcoinVerifySignatureBaseGas +
		BitcoinVerifySignatureGasPerSignature*BitcoinVerifySignatureMaxWitnessSignatures

	// bitcoinWitnessCountOffset is the offset of the CompactSize signature count in a
	// BitcoinKeyWitness: it follows the 32-byte x-only key.
	bitcoinWitnessCountOffset = bitcoinwallet.XOnlyPubKeySize

	abiWordSize = 32
	// bitcoinInputHeadSize is the head of abi.encode(bytes, bytes, bytes32, bool): two offsets,
	// the key and the flag.
	bitcoinInputHeadSize = 4 * abiWordSize
)

var errBitcoinInputABI = errors.New("invalid bitcoin verify signature input encoding")

// bitcoinVerifySignaturePrecompile verifies Bitcoin (BIP340 Schnorr) signatures for the bridge
// contracts. It is called as abi.encode(bytes data, bytes signature, bytes32 xOnlyKey, bool isTx):
//
//   - isTx == false: signature is a 64-byte BIP340 signature over the tagged hash
//     TaggedHash("Skyline/BTC/PoP", data), a proof of possession of the key.
//   - isTx == true: data is a batch record v1 and signature a BitcoinKeyWitness (see the
//     bitcoin-infrastructure wallet package). The witness must carry the key, one valid
//     BIP341 script-path signature for every input of b and cancel_b that the key's script
//     controls, and none for any other input.
//
// The output is the ABI encoding of one bool. Only input that is not an ABI encoding of the
// four arguments is an error (runtime.ErrInvalidInputData). Everything a validator could submit
// (a bad or missing signature, a wrong key, a malformed or oversized record or witness, a wrong
// count) is the plain answer false, so the calling contract can handle it.
type bitcoinVerifySignaturePrecompile struct {
}

// bitcoinVerifySignatureInput is the decoded argument list. The slices alias the input.
type bitcoinVerifySignatureInput struct {
	data      []byte
	signature []byte
	key       bitcoinwallet.XOnlyPubKey
	isTx      bool
}

// gas returns 30,000 for a proof of possession and 30,000 + 3,500 * m for a batch witness, with
// m the signature count at byte 32 of the witness (the byte after the key). An unreadable count,
// or one above the cap, is charged the cap: run() rejects the witness. Input that is not
// ABI-encoded is charged the base gas: run() rejects it at once.
//
// gas runs before run() on every call, so it reads only the ABI offsets and one byte.
func (c *bitcoinVerifySignaturePrecompile) gas(input []byte, _ *chain.ForksInTime) uint64 {
	in, err := parseBitcoinVerifySignatureInput(input)
	if err != nil || !in.isTx {
		return BitcoinVerifySignatureBaseGas
	}

	if len(in.signature) <= bitcoinWitnessCountOffset {
		return BitcoinVerifySignatureMaxGas
	}

	// A CompactSize of 0xfd or more takes more than one byte and is above the cap anyway.
	count := uint64(in.signature[bitcoinWitnessCountOffset])
	if count > BitcoinVerifySignatureMaxWitnessSignatures {
		return BitcoinVerifySignatureMaxGas
	}

	return BitcoinVerifySignatureBaseGas + BitcoinVerifySignatureGasPerSignature*count
}

// run implements the contract interface. It never panics: it indexes only after checking the
// length, and hands the rest to the wallet decoders, which return errors for malformed input.
func (c *bitcoinVerifySignaturePrecompile) run(input []byte, _ types.Address, _ runtime.Host) ([]byte, error) {
	in, err := parseBitcoinVerifySignatureInput(input)
	if err != nil {
		return nil, errors.Join(runtime.ErrInvalidInputData, err)
	}

	if in.isTx {
		return boolToABI(verifyBitcoinBatchWitness(in)), nil
	}

	return boolToABI(bitcoinwallet.VerifyPoP(in.key, in.data, in.signature) == nil), nil
}

// verifyBitcoinBatchWitness checks the cheap conditions first, so that a witness that cannot be
// valid never reaches the record decoder.
func verifyBitcoinBatchWitness(in *bitcoinVerifySignatureInput) bool {
	sig := in.signature

	// the witness is signed by the key the contract passed
	if len(sig) <= bitcoinWitnessCountOffset || !bytes.Equal(sig[:bitcoinWitnessCountOffset], in.key[:]) {
		return false
	}

	// 0 signatures never verifies, more than the cap is not charged for (see gas)
	if count := sig[bitcoinWitnessCountOffset]; count == 0 || count > BitcoinVerifySignatureMaxWitnessSignatures {
		return false
	}

	// VerifyBatchWitness decodes the record and the witness and requires the key to be in exactly
	// one of the two scripts, one signature per input of that script (b first, then cancel_b
	// at len(b.inputs)+j), strictly ascending by index so no input repeats, and every signature
	// to verify against its BIP341 script-path sighash (SIGHASH_DEFAULT).
	return bitcoinwallet.VerifyBatchWitness(in.data, sig, in.key) == nil
}

func boolToABI(v bool) []byte {
	if v {
		return abiBoolTrue
	}

	return abiBoolFalse
}

// parseBitcoinVerifySignatureInput decodes abi.encode(bytes, bytes, bytes32, bool) without
// copying. It accepts only the canonical encoding that abi.encode produces: the data starts right
// after the head, the signature right after the padded data, nothing follows the padded signature,
// the flag is 0 or 1. It runs in constant time.
func parseBitcoinVerifySignatureInput(input []byte) (*bitcoinVerifySignatureInput, error) {
	if len(input) < bitcoinInputHeadSize+2*abiWordSize {
		return nil, errBitcoinInputABI
	}

	if wordAsUint(input[0:abiWordSize]) != bitcoinInputHeadSize {
		return nil, errBitcoinInputABI
	}

	dataLen, ok := abiLength(input, bitcoinInputHeadSize)
	if !ok {
		return nil, errBitcoinInputABI
	}

	dataStart := uint64(bitcoinInputHeadSize + abiWordSize)
	signatureOffset := dataStart + paddedSize(dataLen)

	if wordAsUint(input[abiWordSize:2*abiWordSize]) != signatureOffset ||
		signatureOffset+abiWordSize > uint64(len(input)) {
		return nil, errBitcoinInputABI
	}

	signatureLen, ok := abiLength(input, signatureOffset)
	if !ok {
		return nil, errBitcoinInputABI
	}

	signatureStart := signatureOffset + abiWordSize
	if signatureStart+paddedSize(signatureLen) != uint64(len(input)) {
		return nil, errBitcoinInputABI
	}

	isTx := wordAsUint(input[3*abiWordSize : 4*abiWordSize])
	if isTx > 1 {
		return nil, errBitcoinInputABI
	}

	in := &bitcoinVerifySignatureInput{
		data:      input[dataStart : dataStart+dataLen],
		signature: input[signatureStart : signatureStart+signatureLen],
		isTx:      isTx == 1,
	}
	copy(in.key[:], input[2*abiWordSize:3*abiWordSize])

	return in, nil
}

// wordAsUint returns the 32-byte big-endian word as an uint64, or the maximum when it does not fit.
func wordAsUint(word []byte) uint64 {
	for _, b := range word[:abiWordSize-8] {
		if b != 0 {
			return ^uint64(0)
		}
	}

	return binary.BigEndian.Uint64(word[abiWordSize-8:])
}

// abiLength reads the length word at offset and checks that the bytes it announces are inside
// the input, so the caller's arithmetic cannot overflow.
func abiLength(input []byte, offset uint64) (uint64, bool) {
	length := wordAsUint(input[offset : offset+abiWordSize])
	if length > uint64(len(input)) {
		return 0, false
	}

	return length, true
}

// paddedSize rounds n up to a multiple of the ABI word size. n is at most the input length.
func paddedSize(n uint64) uint64 {
	return (n + abiWordSize - 1) / abiWordSize * abiWordSize
}
