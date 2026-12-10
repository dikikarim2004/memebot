package engine

import "memebot/internal/dexscreener"

func dexStats() dexscreener.Stats {
	return dexscreener.Stats{Found: true, LiquidityUSD: 15000, Volume5mUSD: 5000}
}
