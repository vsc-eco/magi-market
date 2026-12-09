package contract_test

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
)

// ===================================
// 1209 audit, item 8 — token sales are priced per WHOLE token.
// ===================================
//
// `pricePerUnit` used to be charged against the raw smallest-unit amount, so a
// 3-decimal token listed at "10000" (10.000 HBD) charged 10 HBD for 0.001 of
// it — 10 HBD bought 0.0001 STARPRO. Nothing in the listing published the
// token's scale, so no client could have got this right.
//
// The fix reads the token's decimals once at list time, stores them on the
// listing, publishes them on both the event and getTokenListing, and divides
// by 10^decimals at buy time.

// TestFix1209_TokenPriceIsPerWholeToken is the headline: one whole token costs
// exactly the listed price, and a tenth of one costs a tenth of it.
func TestFix1209_TokenPriceIsPerWholeToken(t *testing.T) {
	ct := SetupContractTest()
	InitToken(t, ct)
	InitAssetToken(t, ct)
	InitMarket(t, ct) // feeBps 250 (2.5%)

	seller := ownerAddress
	buyer := "hive:wholebuyer"

	// 5 whole tokens at 3 decimals = 5000 smallest units.
	MintAsset(t, ct, seller, 5000)
	ApproveAssetForMarket(t, ct, seller, 5000)
	MintAndApproveToken(t, ct, buyer, 1000000)

	// 10.000 of the payment token for ONE WHOLE asset token.
	CallMarket(t, ct, "listToken",
		[]byte(fmt.Sprintf(`{"tokenContract":"%s","amount":"5000","paymentToken":"%s","pricePerUnit":"10000","expirationBlock":0,"startBlock":0}`, AssetTokenID, TokenID)),
		nil, seller, "", true, gas, "")

	// Buy one whole token (1000 smallest units) -> pays the listed price once.
	before := QueryTokenBalance(t, ct, buyer)
	CallMarket(t, ct, "buyToken", []byte(`{"listingId":0,"amount":"1000"}`), nil, buyer, "", true, gas, "")
	assert.Equal(t, uint64(10000), before-QueryTokenBalance(t, ct, buyer),
		"one whole token costs the listed price — not 1000x it")
	assert.Equal(t, uint64(1000), QueryAssetBalance(t, ct, buyer), "buyer holds one whole token")

	// Buy a tenth of a token (100 units) -> pays a tenth of the price.
	before = QueryTokenBalance(t, ct, buyer)
	CallMarket(t, ct, "buyToken", []byte(`{"listingId":0,"amount":"100"}`), nil, buyer, "", true, gas, "")
	assert.Equal(t, uint64(1000), before-QueryTokenBalance(t, ct, buyer),
		"a tenth of a token costs a tenth of the price")

	// The scale is on the listing, so a client never has to guess it.
	gl, _, _ := CallMarket(t, ct, "getTokenListing", []byte(`{"listingId":0}`), nil, "hive:anyone", "", true, gas, "")
	assert.Contains(t, gl.Ret, `"decimals":3`)
	assert.Contains(t, gl.Ret, `"pricePerUnit":"10000"`)
}

// TestFix1209_TokenSaleRejectsADustFreebie is the guard that matters most.
// The division truncates, so without a zero check a buyer could ask for an
// amount small enough to round the total to nothing and walk off with the
// asset for free.
func TestFix1209_TokenSaleRejectsADustFreebie(t *testing.T) {
	ct := SetupContractTest()
	InitToken(t, ct)
	InitAssetToken(t, ct)
	InitMarket(t, ct)

	seller := ownerAddress
	buyer := "hive:dustbuyer"

	MintAsset(t, ct, seller, 5000)
	ApproveAssetForMarket(t, ct, seller, 5000)
	MintAndApproveToken(t, ct, buyer, 1000000)

	// 999 per whole token: a 1-unit buy is 999/1000, which truncates to 0.
	CallMarket(t, ct, "listToken",
		[]byte(fmt.Sprintf(`{"tokenContract":"%s","amount":"5000","paymentToken":"%s","pricePerUnit":"999","expirationBlock":0,"startBlock":0}`, AssetTokenID, TokenID)),
		nil, seller, "", true, gas, "")

	before := QueryTokenBalance(t, ct, buyer)
	CallMarket(t, ct, "buyToken", []byte(`{"listingId":0,"amount":"1"}`), nil, buyer, "", false, gas,
		"Amount too small to charge for at this price")
	assert.Equal(t, uint64(0), QueryAssetBalance(t, ct, buyer), "no free asset")
	assert.Equal(t, before, QueryTokenBalance(t, ct, buyer), "and nothing was taken either")

	// Just above the floor it goes through, and the truncation costs the buyer
	// at most one smallest unit of the payment token.
	CallMarket(t, ct, "buyToken", []byte(`{"listingId":0,"amount":"2"}`), nil, buyer, "", true, gas, "")
	assert.Equal(t, uint64(1), before-QueryTokenBalance(t, ct, buyer),
		"999*2/1000 = 1 after truncation")
	assert.Equal(t, uint64(2), QueryAssetBalance(t, ct, buyer))
}

// TestFix1209_TokenListingRefusesAnUnchargeablePrice stops the mistake one
// step earlier: a price so low that even the WHOLE listed amount rounds to
// nothing is a typo, and it would otherwise sit there as a free-asset faucet
// waiting for someone to notice.
func TestFix1209_TokenListingRefusesAnUnchargeablePrice(t *testing.T) {
	ct := SetupContractTest()
	InitToken(t, ct)
	InitAssetToken(t, ct)
	InitMarket(t, ct)

	seller := ownerAddress
	MintAsset(t, ct, seller, 100)
	ApproveAssetForMarket(t, ct, seller, 100)

	// 0.1 of a token listed at 1 per whole token = a total of 0.
	CallMarket(t, ct, "listToken",
		[]byte(fmt.Sprintf(`{"tokenContract":"%s","amount":"100","paymentToken":"%s","pricePerUnit":"1","expirationBlock":0,"startBlock":0}`, AssetTokenID, TokenID)),
		nil, seller, "", false, gas, "Price is too low for this token's decimals")
}

// TestFix1209_TokenListingNeedsReadableDecimals pins the fail-closed choice. A
// token whose scale the market cannot read is a token the market cannot price,
// and guessing a scale is what produced this bug. The NFT contract has no
// token_decimals, so it stands in for any contract that does not publish one.
func TestFix1209_TokenListingNeedsReadableDecimals(t *testing.T) {
	ct := SetupContractTest()
	InitToken(t, ct)
	InitAssetToken(t, ct)
	InitMarket(t, ct)

	seller := ownerAddress
	CallMarket(t, ct, "listToken",
		[]byte(fmt.Sprintf(`{"tokenContract":"%s","amount":"100","paymentToken":"%s","pricePerUnit":"1000","expirationBlock":0,"startBlock":0}`, NftContractID, TokenID)),
		nil, seller, "", false, gas, "Cannot read token decimals")
}
