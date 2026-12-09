package contract_test

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
)

// ===================================
// 1209 audit, item 6 — a seller cannot pull the advertised rare and leave the
// bucket selling the old odds, and nobody pays for the discovery.
// ===================================
//
// The market never takes custody of bucket stock: the seller keeps it and
// grants an approval. So a seller CAN move a listed token away after listing.
// The published entry table is exactly what a buyer computes their odds from,
// so once the advertised rare is gone that table is a lie.
//
// The contract used to drop the dead entry, redraw and deliver something else.
// The buyer went home with a card, but they had paid full price for odds the
// bucket no longer had. Now the purchase is CANCELLED: no payment, no
// delivery, and the bucket is closed so nobody after them is sold the same
// stale table.
//
// The cancel is NOT an abort. An abort reverts every state write in the call,
// so it would revert the close too — and then the next buyer walks into the
// same dead entry, and the one after that, each losing RC. Returning normally
// without touching the payment path is what makes both halves hold at once:
// the buyer is charged nothing AND the bucket really closes.

// TestFix1209_DeadEntryCancelsAndClosesTheBucket is the headline case.
//
// The pulled entry carries the dominant weight so one draw lands on it: the
// point under test is what happens WHEN a draw finds a dead entry, not how
// long it takes to find one.
func TestFix1209_DeadEntryCancelsAndClosesTheBucket(t *testing.T) {
	ct := SetupContractTest()
	InitFullSetup(t, ct)

	seller := ownerAddress
	buyer := "hive:rugbuyer1"
	next := "hive:rugbuyer2"

	MintNft(t, ct, seller, "pulled", 50, 100)
	MintNft(t, ct, seller, "stays", 5, 100)
	ApproveNftForMarket(t, ct, seller)
	MintAndApproveToken(t, ct, buyer, 100000)
	MintAndApproveToken(t, ct, next, 100000)

	id := listBucket(t, ct, seller,
		bucketEntriesJSON([][2]string{{"pulled", "50"}, {"stays", "5"}}), "1000", "0", "[]")

	// The seller moves the listed stock away AFTER listing. The bucket still
	// advertises 55 units; only 5 are really there.
	away := fmt.Sprintf(`{"from":"%s","to":"hive:elsewhere","id":"pulled","amount":50,"data":""}`, seller)
	CallNft(t, ct, "safeTransferFrom", []byte(away), nil, seller, true, gas, "")
	assert.Equal(t, uint64(0), QueryNftBalance(t, ct, seller, "pulled"), "stock is gone")

	buy := fmt.Sprintf(`{"bucketId":%d,"mode":"single","quantity":1,"maxTotalPrice":""}`, id)
	payBefore := QueryTokenBalance(t, ct, buyer)
	res, _, logs := CallMarket(t, ct, "buyFromBucket", []byte(buy), nil, buyer, "", true, gas, "")

	// THE FIX, half one: the honest buyer keeps their money.
	assert.Contains(t, res.Ret, `"success":false`, "the purchase was cancelled")
	assert.Equal(t, payBefore, QueryTokenBalance(t, ct, buyer),
		"an honest buyer pays nothing to discover the seller pulled the stock")
	assert.Equal(t, uint64(0), QueryNftBalance(t, ct, buyer, "stays"), "and receives nothing")
	assert.Equal(t, uint64(0), QueryNftBalance(t, ct, buyer, "pulled"),
		"a unit the seller no longer holds is never delivered")
	assert.Empty(t, FindEventsInLogs(logs, "bucket_purchase"), "no purchase to report")
	assert.Empty(t, FindEventsInLogs(logs, "bucket_draw"), "and no draw was delivered")

	// THE FIX, half two: the close survives, because this is not an abort.
	AssertEventEmitted(t, logs, "bucket_entry_dropped")
	AssertEventEmitted(t, logs, "bucket_delisted")
	assert.Empty(t, FindEventsInLogs(logs, "bucket_sold_out"),
		"closed by the dead entry, not by selling out")

	// So the next buyer is refused outright rather than losing RC to the same
	// dead entry — which is exactly what an abort-based fix could not give.
	CallMarket(t, ct, "buyFromBucket", []byte(buy), nil, next, "", false, gas, "Bucket not active")
	assert.Equal(t, uint64(5), QueryNftBalance(t, ct, seller, "stays"),
		"the seller keeps every unit — custody never moved")
}

// TestFix1209_RevokedApprovalAlsoCancelsAndCloses covers the other way an entry
// dies. Pulling the token is one route; revoking the market's approval while
// still holding it is the other, and it is the cheaper attack — the seller
// keeps the asset. It must land on the same cancel-and-close path.
func TestFix1209_RevokedApprovalAlsoCancelsAndCloses(t *testing.T) {
	ct := SetupContractTest()
	InitFullSetup(t, ct)

	seller := ownerAddress
	buyer := "hive:revokebuyer"

	MintNft(t, ct, seller, "only", 5, 100)
	ApproveNftForMarket(t, ct, seller)
	MintAndApproveToken(t, ct, buyer, 100000)

	id := listBucket(t, ct, seller, bucketEntriesJSON([][2]string{{"only", "5"}}), "1000", "0", "[]")

	// Revoke the operator approval AFTER listing, keeping the tokens.
	revoke := fmt.Sprintf(`{"operator":"%s","approved":false}`, MarketContractAddress)
	CallNft(t, ct, "setApprovalForAll", []byte(revoke), nil, seller, true, gas, "")

	buy := fmt.Sprintf(`{"bucketId":%d,"mode":"single","quantity":1,"maxTotalPrice":""}`, id)
	payBefore := QueryTokenBalance(t, ct, buyer)
	res, _, logs := CallMarket(t, ct, "buyFromBucket", []byte(buy), nil, buyer, "", true, gas, "")

	assert.Contains(t, res.Ret, `"success":false`, "cancelled")
	assert.Equal(t, payBefore, QueryTokenBalance(t, ct, buyer), "charged nothing")
	assert.Equal(t, uint64(5), QueryNftBalance(t, ct, seller, "only"), "custody never moved")
	AssertEventContains(t, logs, "bucket_entry_dropped", "approval revoked")
	AssertEventEmitted(t, logs, "bucket_delisted")

	// Closed — the seller does not get to keep a live listing they have made
	// undeliverable.
	CallMarket(t, ct, "buyFromBucket", []byte(buy), nil, buyer, "", false, gas, "Bucket not active")
}

// TestFix1209_PartialMoveDoesNotCancel pins the line the fix draws. A seller
// who moves SOME units of a multi-unit entry leaves it deliverable, and the
// contract shrinks it to what is genuinely backed — so the published odds stay
// true to the contents and the sale must go through.
//
// Cancelling here would be the wrong trade: it would hand anyone a way to
// grief a bucket by buying one common off the seller on another venue, and it
// would deny a buyer the card the seller can still deliver. A one-unit entry —
// which is what a rare is — can only ever go fully dead, so the rug-pull always
// lands on the cancel path above.
func TestFix1209_PartialMoveDoesNotCancel(t *testing.T) {
	ct := SetupContractTest()
	InitFullSetup(t, ct)

	seller := ownerAddress
	buyer := "hive:partialbuyer"

	MintNft(t, ct, seller, "many", 10, 100)
	ApproveNftForMarket(t, ct, seller)
	MintAndApproveToken(t, ct, buyer, 100000)

	id := listBucket(t, ct, seller, bucketEntriesJSON([][2]string{{"many", "10"}}), "1000", "0", "[]")

	// Move 4 of the 10 away: the entry is now backed by 6, not dead.
	away := fmt.Sprintf(`{"from":"%s","to":"hive:elsewhere","id":"many","amount":4,"data":""}`, seller)
	CallNft(t, ct, "safeTransferFrom", []byte(away), nil, seller, true, gas, "")

	buy := fmt.Sprintf(`{"bucketId":%d,"mode":"single","quantity":1,"maxTotalPrice":""}`, id)
	res, _, logs := CallMarket(t, ct, "buyFromBucket", []byte(buy), nil, buyer, "", true, gas, "")
	assert.Contains(t, res.Ret, `"success":true`, "a shrunk entry is still a sale")
	assert.Empty(t, FindEventsInLogs(logs, "bucket_entry_dropped"),
		"a partially-moved entry is shrunk, not dropped")
	assert.Empty(t, FindEventsInLogs(logs, "bucket_delisted"), "and the bucket stays open")
	assert.Equal(t, uint64(1), QueryNftBalance(t, ct, buyer, "many"), "still delivers")

	// Still sellable.
	CallMarket(t, ct, "buyFromBucket", []byte(buy), nil, buyer, "", true, gas, "")
	assert.Equal(t, uint64(2), QueryNftBalance(t, ct, buyer, "many"))
}

// TestFix1209_CancelledPackSellsNothingAtAll guards the money path on a
// MULTI-draw purchase. A pack draws several times, so the dead entry can be
// found on draw four with three cards already picked in memory. Nothing of
// that may reach the chain: no partial delivery, no partial charge, and the
// unit counters must be left exactly as they were.
func TestFix1209_CancelledPackSellsNothingAtAll(t *testing.T) {
	ct := SetupContractTest()
	InitFullSetup(t, ct)

	seller := ownerAddress
	buyer := "hive:packcancelbuyer"
	probe := "hive:packprobe"

	// One dominant dead entry plus plenty of live stock, so a five-draw pack
	// picks live cards before it trips over the dead one.
	MintNft(t, ct, seller, "pulled", 40, 100)
	MintNft(t, ct, seller, "live1", 30, 100)
	MintNft(t, ct, seller, "live2", 30, 100)
	ApproveNftForMarket(t, ct, seller)
	MintAndApproveToken(t, ct, buyer, 100000)
	MintAndApproveToken(t, ct, probe, 100000)

	listPayload := fmt.Sprintf(
		`{"nftContract":"%s","entries":%s,"paymentToken":"%s","pricePerDraw":"0","pricePerPack":"5000","packDraws":[5],"expirationBlock":0}`,
		NftContractID,
		bucketEntriesJSON([][2]string{{"pulled", "40"}, {"live1", "30"}, {"live2", "30"}}),
		TokenID)
	listRes, _, _ := CallMarket(t, ct, "listBucket", []byte(listPayload), nil, seller, "", true, gas, "")
	id := ParseCreated(listRes).Id

	away := fmt.Sprintf(`{"from":"%s","to":"hive:elsewhere","id":"pulled","amount":40,"data":""}`, seller)
	CallNft(t, ct, "safeTransferFrom", []byte(away), nil, seller, true, gas, "")

	pack := fmt.Sprintf(`{"bucketId":%d,"mode":"pack","quantity":1,"maxTotalPrice":""}`, id)
	payBefore := QueryTokenBalance(t, ct, buyer)
	sellerPayBefore := QueryTokenBalance(t, ct, seller)
	feeBefore := QueryTokenBalance(t, ct, feeRecipientAddress)

	res, _, logs := CallMarket(t, ct, "buyFromBucket", []byte(pack), nil, buyer, "", true, gas, "")
	assert.Contains(t, res.Ret, `"success":false`, "cancelled mid-pack")

	// Not one unit, not one satoshi of it landed.
	assert.Equal(t, payBefore, QueryTokenBalance(t, ct, buyer), "buyer charged nothing")
	assert.Equal(t, sellerPayBefore, QueryTokenBalance(t, ct, seller), "seller paid nothing")
	assert.Equal(t, feeBefore, QueryTokenBalance(t, ct, feeRecipientAddress), "no fee taken")
	assert.Equal(t, uint64(0), QueryTokenBalance(t, ct, MarketContractAddress), "no escrow residual")
	for _, tid := range []string{"pulled", "live1", "live2"} {
		assert.Equal(t, uint64(0), QueryNftBalance(t, ct, buyer, tid),
			"no card from a cancelled pack: "+tid)
	}
	assert.Equal(t, uint64(30), QueryNftBalance(t, ct, seller, "live1"), "live stock untouched")
	assert.Equal(t, uint64(30), QueryNftBalance(t, ct, seller, "live2"), "live stock untouched")
	AssertEventEmitted(t, logs, "bucket_delisted")

	// The in-memory draw table was NOT flushed, so the counters still describe
	// the bucket as it was. The close is the only write that survived.
	CallMarket(t, ct, "buyFromBucket", []byte(pack), nil, probe, "", false, gas, "Bucket not active")
}
