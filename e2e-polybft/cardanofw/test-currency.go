package cardanofw

import "math/big"

const (
	DfmDecimals     = 6
	WeiDecimals     = 18
	LamportDecimals = 9
	SatoshiDecimals = 8
)

func WeiToChainNativeTokenAmount(chainID string, weiAmount *big.Int) *big.Int {
	if IsCardanoChain(chainID) {
		return WeiToDfm(weiAmount)
	}

	return weiAmount
}

func ChainNativeTokenAmountToWei(chainID string, nativeTokenAmount *big.Int) *big.Int {
	if IsCardanoChain(chainID) {
		return DfmToWei(nativeTokenAmount)
	}

	return nativeTokenAmount
}

func ApexToDfm(apex *big.Int) *big.Int {
	dfm := new(big.Int).Set(apex)
	base := big.NewInt(10)

	return dfm.Mul(dfm, base.Exp(base, big.NewInt(DfmDecimals), nil))
}

func DfmToApex(dfm *big.Int) *big.Int {
	apex := new(big.Int).Set(dfm)
	base := big.NewInt(10)

	return apex.Div(apex, base.Exp(base, big.NewInt(DfmDecimals), nil))
}

func ApexToWei(apex *big.Int) *big.Int {
	wei := new(big.Int).Set(apex)
	base := big.NewInt(10)

	return wei.Mul(wei, base.Exp(base, big.NewInt(WeiDecimals), nil))
}

func DfmToWei(dfm *big.Int) *big.Int {
	wei := new(big.Int).Set(dfm)
	base := big.NewInt(10)

	return wei.Mul(wei, base.Exp(base, big.NewInt(WeiDecimals-DfmDecimals), nil))
}

// LamportToWei converts lamports (9 decimals) to wei (18 decimals): 1 SOL = 10^9 lamports = 10^18 wei.
func LamportToWei(lamport *big.Int) *big.Int {
	wei := new(big.Int).Set(lamport)
	base := big.NewInt(10)

	return wei.Mul(wei, base.Exp(base, big.NewInt(WeiDecimals-LamportDecimals), nil))
}

// WeiToLamport converts wei (18 decimals) to lamports (9 decimals).
func WeiToLamport(wei *big.Int) *big.Int {
	lamport := new(big.Int).Set(wei)
	base := big.NewInt(10)

	return lamport.Div(lamport, base.Exp(base, big.NewInt(WeiDecimals-LamportDecimals), nil))
}

// SolanaToLamport converts SOL (human unit) to lamports: 1 SOL = 10^9 lamports.
func SolanaToLamport(solana *big.Int) *big.Int {
	out := new(big.Int).Set(solana)
	base := big.NewInt(10)

	return out.Mul(out, base.Exp(base, big.NewInt(LamportDecimals), nil))
}

// LamportToSolana converts lamports to SOL: 10^9 lamports = 1 SOL.
func LamportToSolana(lamport *big.Int) *big.Int {
	out := new(big.Int).Set(lamport)
	base := big.NewInt(10)

	return out.Div(out, base.Exp(base, big.NewInt(LamportDecimals), nil))
}

func SolanaToWei(solana *big.Int) *big.Int {
	out := new(big.Int).Set(solana)
	base := big.NewInt(10)

	return out.Mul(out, base.Exp(base, big.NewInt(WeiDecimals), nil))
}

func WeiToSolana(wei *big.Int) *big.Int {
	out := new(big.Int).Set(wei)
	base := big.NewInt(10)

	return out.Div(out, base.Exp(base, big.NewInt(WeiDecimals), nil))
}

// SatToWei converts satoshis (8 decimals) to wei (18 decimals): 1 BTC = 10^8 sat = 10^18 wei.
func SatToWei(sat *big.Int) *big.Int {
	wei := new(big.Int).Set(sat)
	base := big.NewInt(10)

	return wei.Mul(wei, base.Exp(base, big.NewInt(WeiDecimals-SatoshiDecimals), nil))
}

// WeiToSat converts wei (18 decimals) to satoshis (8 decimals), rounding down.
func WeiToSat(wei *big.Int) *big.Int {
	sat := new(big.Int).Set(wei)
	base := big.NewInt(10)

	return sat.Div(sat, base.Exp(base, big.NewInt(WeiDecimals-SatoshiDecimals), nil))
}

// BtcToSat converts BTC (human unit) to satoshis: 1 BTC = 10^8 sat.
func BtcToSat(btc *big.Int) *big.Int {
	out := new(big.Int).Set(btc)
	base := big.NewInt(10)

	return out.Mul(out, base.Exp(base, big.NewInt(SatoshiDecimals), nil))
}

// SatToBtc converts satoshis to whole BTC, rounding down.
func SatToBtc(sat *big.Int) *big.Int {
	out := new(big.Int).Set(sat)
	base := big.NewInt(10)

	return out.Div(out, base.Exp(base, big.NewInt(SatoshiDecimals), nil))
}

// BtcToWei converts whole BTC to wei: 1 BTC = 10^18 wei.
func BtcToWei(btc *big.Int) *big.Int {
	return ApexToWei(btc)
}

// WeiToBtc converts wei to whole BTC, rounding down.
func WeiToBtc(wei *big.Int) *big.Int {
	out := new(big.Int).Set(wei)
	base := big.NewInt(10)

	return out.Div(out, base.Exp(base, big.NewInt(WeiDecimals), nil))
}

// WBTCDecimals returns the decimals of wBTC on a chain: Cardano chains count in dfm (6),
// Solana in lamports (9) and EVM chains in wei (18). Bitcoin itself has 8 (satoshis).
func WBTCDecimals(chainID string) uint8 {
	switch {
	case chainID == ChainIDBitcoin:
		return SatoshiDecimals
	case IsCardanoChain(chainID):
		return DfmDecimals
	case chainID == ChainIDSolana:
		return LamportDecimals
	default:
		return WeiDecimals
	}
}

// WeiToWBTCAmount converts a wei amount to the units of wBTC (or BTC) on the chain, see WBTCDecimals.
func WeiToWBTCAmount(chainID string, wei *big.Int) *big.Int {
	divisor := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(WeiDecimals-WBTCDecimals(chainID))), nil)

	return new(big.Int).Div(wei, divisor)
}

// WBTCAmountToWei converts an amount in the units of wBTC (or BTC) on the chain to wei.
func WBTCAmountToWei(chainID string, amount *big.Int) *big.Int {
	multiplier := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(WeiDecimals-WBTCDecimals(chainID))), nil)

	return new(big.Int).Mul(amount, multiplier)
}

func WeiToDfm(wei *big.Int) *big.Int {
	dfm := new(big.Int).Set(wei)
	base := big.NewInt(10)
	dfm.Div(dfm, base.Exp(base, big.NewInt(WeiDecimals-DfmDecimals), nil))

	return dfm
}

func WeiToDfmCeil(wei *big.Int) *big.Int {
	dfm := new(big.Int).Set(wei)
	base := big.NewInt(10)
	mod := new(big.Int)
	dfm.DivMod(dfm, base.Exp(base, big.NewInt(WeiDecimals-DfmDecimals), nil), mod)

	if mod.BitLen() > 0 { // for zero big.Int BitLen() == 0
		dfm.Add(dfm, big.NewInt(1))
	}

	return dfm
}
