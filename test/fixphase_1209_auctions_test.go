package contract_test

// Fix phase 2026-12-09: audit items 4 and 5 (12-08 report) — the two ways an
// auction could be frozen with a bid and an NFT inside it.

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
)

// Item 4: setAntiSnipeBlocks had no upper bound. At 1e12 every auction that
// received a bid had its end pushed ~1e12 blocks out; setting the value back
// did not undo it, and settle, cancel and emergencyWithdraw all refused — so
// the bid and the NFT were locked for good.
func TestFix1209_AntiSnipeValueIsCapped(t *testing.T) {
	ct := SetupContractTest()
	InitFullSetup(t, ct)

	CallMarket(t, ct, "setAntiSnipeBlocks", []byte(`{"antiSnipeBlocks":1000000000000}`),
		nil, ownerAddress, "", false, gas, "must be <= 1200")
	// The documented maximum is still accepted, so the feature keeps working.
	CallMarket(t, ct, "setAntiSnipeBlocks", []byte(`{"antiSnipeBlocks":1200}`),
		nil, ownerAddress, "", true, gas, "")
}

// Item 4, second half: the per-bid cap alone is not enough, because the number
// of late bids is unbounded. The end may never move more than
// MaxAntiSnipeTotalExtension (28800) past the end the auction was CREATED with,
// and the auction must remain settleable.
func TestFix1209_AntiSnipeExtensionIsBoundedAndStillSettles(t *testing.T) {
	ct := SetupContractTest()
	InitFullSetup(t, ct)
	MintNft(t, ct, ownerAddress, "1", 1, 1)
	ApproveNftForMarket(t, ct, ownerAddress)
	CallMarket(t, ct, "setAntiSnipeBlocks", []byte(`{"antiSnipeBlocks":1200}`), nil, ownerAddress, "", true, gas, "")

	ct.BlockHeight = 100
	auction := fmt.Sprintf(`{"nftContract":"%s","tokenId":"1","amount":1,"paymentToken":"%s","auctionType":"english","startPrice":"1000","endPrice":"0","startBlock":100,"endBlock":200}`, NftContractID, TokenID)
	CallMarket(t, ct, "createAuction", []byte(auction), nil, ownerAddress, "", true, gas, "")

	bidder := "hive:bidder"
	// Generous allowance on purpose: every bid consumes allowance cumulatively
	// even though the superseded bid is refunded, and this test places ~25 of
	// them to drive the end into the cap.
	MintAndApproveToken(t, ct, bidder, 5000000)
	// ~25 calls from one account exhausts the harness's default RC, which shows
	// up as "minimum RC requirement is not met" and "cost limit exceeded".
	FundRc(t, ct, bidder, 1000000)

	// Bid repeatedly, each one just before the current end, to drive the end
	// as far out as the contract will allow. One bid alone stays well inside
	// the cap, so it would not detect the old behaviour — the walk is the test.
	end := uint64(200)
	bid := uint64(2000)
	for i := 0; i < 40; i++ {
		ct.BlockHeight = end - 1
		CallMarket(t, ct, "placeBid", []byte(fmt.Sprintf(`{"auctionId":0,"bidAmount":"%d"}`, bid)),
			nil, bidder, "", true, gas, "")
		res, _, _ := CallMarket(t, ct, "getAuction", []byte(`{"auctionId":0}`), nil, bidder, "", true, gas, "")
		next := ParseAuction(res).EndBlock
		if next == end {
			break // the cap has been reached; further bids no longer move it
		}
		end = next
		bid += 500
	}
	extended := end
	assert.Greater(t, extended, uint64(200), "a late bid should extend the end")
	assert.LessOrEqual(t, extended, uint64(200+28800),
		"however many late bids arrive, the end must stay within one day of the auction's ORIGINAL end, got %d", extended)

	// And the auction is still settleable: the lock is gone.
	ct.BlockHeight = extended + 1
	CallMarket(t, ct, "settleAuction", []byte(`{"auctionId":0}`), nil, "hive:anyone", "", true, bigGas, "")
	assert.Equal(t, uint64(1), QueryNftBalance(t, ct, bidder, "1"), "the winner got the NFT")
}

// Item 5: settleAuction re-validated the payment-token whitelist. Removing a
// token after a bid froze the auction outright — settle aborted, cancel refused
// because the auction had bids, and emergencyWithdraw refused a token that was
// ever whitelisted. The bid is already escrowed in that token, so paying it out
// is the only way to return it.
func TestFix1209_SettleSurvivesPaymentTokenRemoval(t *testing.T) {
	ct := SetupContractTest()
	InitFullSetup(t, ct)
	seller := ownerAddress
	MintNft(t, ct, seller, "1", 1, 1)
	ApproveNftForMarket(t, ct, seller)

	ct.BlockHeight = 100
	auction := fmt.Sprintf(`{"nftContract":"%s","tokenId":"1","amount":1,"paymentToken":"%s","auctionType":"english","startPrice":"1000","endPrice":"0","startBlock":100,"endBlock":200}`, NftContractID, TokenID)
	CallMarket(t, ct, "createAuction", []byte(auction), nil, seller, "", true, gas, "")

	bidder := "hive:bidder"
	MintAndApproveToken(t, ct, bidder, 100000)
	ct.BlockHeight = 150
	CallMarket(t, ct, "placeBid", []byte(`{"auctionId":0,"bidAmount":"5000"}`), nil, bidder, "", true, gas, "")

	// The owner de-whitelists the token the live bid is denominated in.
	CallMarket(t, ct, "removePaymentToken", []byte(fmt.Sprintf(`{"token":"%s"}`, TokenID)),
		nil, ownerAddress, "", true, gas, "")

	sellerBefore := QueryTokenBalance(t, ct, seller)
	ct.BlockHeight = 201
	CallMarket(t, ct, "settleAuction", []byte(`{"auctionId":0}`), nil, "hive:anyone", "", true, bigGas, "")

	assert.Equal(t, uint64(1), QueryNftBalance(t, ct, bidder, "1"), "the winner got the NFT")
	assert.Greater(t, QueryTokenBalance(t, ct, seller), sellerBefore, "the seller was paid")
	assert.Equal(t, uint64(0), QueryTokenBalance(t, ct, MarketContractAddress),
		"no escrow was left stranded in the market")

	// The whitelist still gates the paths that TAKE money.
	MintNft(t, ct, seller, "2", 1, 1)
	list := fmt.Sprintf(`{"nftContract":"%s","tokenId":"2","amount":1,"paymentToken":"%s","pricePerUnit":"1000"}`, NftContractID, TokenID)
	CallMarket(t, ct, "list", []byte(list), nil, seller, "", false, gas, "Payment token not allowed")
}
