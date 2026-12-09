package contract_test

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
)

// ===================================
// 1209 audit, item 6 — a seller cannot pull the advertised rare and leave the
// bucket selling the old odds.
// ===================================
//
// The market never takes custody of bucket stock: the seller keeps it and
// grants an approval. So a seller CAN move a listed token away after listing,
// and until this fix the bucket carried on selling. The published entry table
// is exactly what a buyer computes their odds from, so once the advertised
// rare is gone that table is a lie and every later buyer is quoted odds that
// no longer exist.
//
// The fix closes the bucket on the first draw that lands on a dead entry. It
// cannot be an abort: an abort reverts every state write in the call, the
// close included, so the bucket would stay open and the next buyer would hit
// the same dead entry. The purchase in flight therefore still completes from
// the live entries — the buyer has paid for a draw and gets one — and nobody
// buys into the stale table after them.

// TestFix1209_DeadEntryClosesTheBucket is the headline case: listed stock is
// pulled, the buyer in flight is still served, and the bucket is shut with
// live units still in it.
//
// The pulled entry carries the dominant weight so one draw lands on it: the
// point under test is what happens WHEN a draw finds a dead entry, not how
// long it takes to find one.
func TestFix1209_DeadEntryClosesTheBucket(t *testing.T) {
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
	_, _, logs := CallMarket(t, ct, "buyFromBucket", []byte(buy), nil, buyer, "", true, gas, "")

	// The buyer paid for a draw, so the buyer gets one — from what is live.
	AssertEventEmitted(t, logs, "bucket_entry_dropped")
	assert.Equal(t, uint64(1), QueryNftBalance(t, ct, buyer, "stays"), "delivered from the live entry")
	assert.Equal(t, uint64(0), QueryNftBalance(t, ct, buyer, "pulled"),
		"a unit the seller no longer holds is never delivered")

	// THE FIX: the close is on the record, and it is not a sell-out — four
	// live units are still in the bucket.
	AssertEventContains(t, logs, "bucket_purchase", `"unitsLeft":4`)
	AssertEventEmitted(t, logs, "bucket_delisted")
	assert.Empty(t, FindEventsInLogs(logs, "bucket_sold_out"),
		"closed by the dead entry, not by selling out")

	// So nobody buys into the stale odds after them.
	CallMarket(t, ct, "buyFromBucket", []byte(buy), nil, next, "", false, gas, "Bucket not active")
	assert.Equal(t, uint64(4), QueryNftBalance(t, ct, seller, "stays"),
		"the seller keeps the unsold units — custody never moved")
}

// TestFix1209_RevokedApprovalAlsoClosesTheBucket covers the other way an entry
// dies. Pulling the token is one route; revoking the market's approval while
// still holding it is the other, and it is the cheaper attack — the seller
// keeps the asset.
func TestFix1209_RevokedApprovalAlsoClosesTheBucket(t *testing.T) {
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

	// Every entry is now dead, so the draw prunes the only one, finds the stack
	// at zero and reverts the whole purchase — the close included. That is
	// correct and it is still fail-closed: the buyer pays nothing, and the next
	// buyer hits exactly the same wall, so nothing is ever sold from a bucket
	// whose stock the seller has locked away.
	//
	// The abort says "sold out" rather than naming the revoked approval. That
	// is the pre-existing message for a stack pruned to empty (see
	// TestBucketMaxStaleRetriesBoundsPruning) and it is pinned here because the
	// revert also discards the bucket_entry_dropped event, so this string is
	// the only thing the buyer gets.
	buy := fmt.Sprintf(`{"bucketId":%d,"mode":"single","quantity":1,"maxTotalPrice":""}`, id)
	before := QueryTokenBalance(t, ct, buyer)
	CallMarket(t, ct, "buyFromBucket", []byte(buy), nil, buyer, "", false, gas,
		"Bucket stack is sold out")
	assert.Equal(t, before, QueryTokenBalance(t, ct, buyer),
		"an undeliverable purchase costs nothing but RC")
	assert.Equal(t, uint64(5), QueryNftBalance(t, ct, seller, "only"),
		"custody never moved")

	// The revert left the bucket open — and that is harmless, because the wall
	// is the stock, not the flag: a second buyer gets the same refusal.
	CallMarket(t, ct, "buyFromBucket", []byte(buy), nil, "hive:revokebuyer2", "", false, gas,
		"Bucket stack is sold out")
}

// TestFix1209_PartialMoveDoesNotCloseTheBucket pins the line the fix draws. A
// seller who moves SOME units of a multi-unit entry leaves it deliverable, and
// the contract shrinks the entry to what is genuinely backed — so the
// published odds stay true to the contents and the bucket must stay open.
// Closing here would let anyone grief a bucket by buying a common off the
// seller on another venue.
func TestFix1209_PartialMoveDoesNotCloseTheBucket(t *testing.T) {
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
	_, _, logs := CallMarket(t, ct, "buyFromBucket", []byte(buy), nil, buyer, "", true, gas, "")
	assert.Empty(t, FindEventsInLogs(logs, "bucket_entry_dropped"),
		"a partially-moved entry is shrunk, not dropped")
	assert.Empty(t, FindEventsInLogs(logs, "bucket_delisted"),
		"and the bucket stays open")
	assert.Equal(t, uint64(1), QueryNftBalance(t, ct, buyer, "many"), "still delivers")

	// Still sellable.
	CallMarket(t, ct, "buyFromBucket", []byte(buy), nil, buyer, "", true, gas, "")
	assert.Equal(t, uint64(2), QueryNftBalance(t, ct, buyer, "many"))
}
