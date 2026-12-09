package contract_test

// Fix phase 2026-12-09: the market's caller chokepoint now requires ACTIVE
// authority (audit item 2, 12-08 report).
//
// Background: msg.caller says WHO is calling, never WITH WHICH KEY. Since
// go-vsc-node f351a775 (2025-10-08) the node fills msg.caller in from
// required_posting_auths when no active auth is present, so a transaction
// signed with only a POSTING key — the key users hand to every dApp and bot —
// used to pass straight through getCaller()/getOwner().
//
// TestFix1128_PostingOnlyCallCannotPullTheCallersTokens already covers the
// narrow case requireCallerActiveFor guarded: a pull FROM the caller's own
// balance. The surfaces below move no assets out of the caller, so that guard
// never fired on them, and they are exactly what the 12-08 report's PoCs used.

import (
	"encoding/json"
	"fmt"
	"testing"

	"vsc-node/lib/test_utils"
	stateEngine "vsc-node/modules/state-processing"

	"github.com/stretchr/testify/assert"
)

// callPosting makes the call the node WOULD accept: required_auths empty, the
// caller present only in required_posting_auths.
func callPosting(ct *test_utils.ContractTest, id, action, payload, caller string) test_utils.ContractTestCallResult {
	return ct.Call(stateEngine.TxVscCallContract{
		Caller: caller,
		Self: stateEngine.TxSelf{
			TxId:                 "posting-" + action,
			BlockId:              "05a995bf3a096cb001d6f541f46e6f67394cea62",
			Timestamp:            defaultTimestamp,
			RequiredAuths:        []string{},
			RequiredPostingAuths: []string{caller},
		},
		ContractId: id,
		Action:     action,
		Payload:    json.RawMessage(payload),
		RcLimit:    10000,
	})
}

// A posting key must not be able to list someone else's market-approved NFTs,
// redirect their royalties, or list mint spots on their collection.
func TestFix1209_PostingOnlyCannotActAsAUser(t *testing.T) {
	ct := SetupContractTest()
	InitFullSetup(t, ct)
	victim := ownerAddress
	MintNft(t, ct, victim, "1", 10, 100)
	ApproveNftForMarket(t, ct, victim)

	listAt1 := fmt.Sprintf(`{"nftContract":"%s","tokenId":"1","amount":1,"paymentToken":"%s","pricePerUnit":"1"}`, NftContractID, TokenID)
	royaltyGrab := fmt.Sprintf(`{"nftContract":"%s","royaltyBps":1000,"royaltyRecipient":"hive:attacker"}`, NftContractID)

	for _, c := range []struct{ action, payload, what string }{
		{"list", listAt1, "listed the victim's approved NFT at 1 unit"},
		{"setRoyalty", royaltyGrab, "redirected the victim's royalties"},
	} {
		res := callPosting(ct, MarketContractID, c.action, c.payload, victim)
		assert.False(t, res.Success, "a posting-only %s %s: %s", c.action, c.what, res.Ret)
		assert.Contains(t, res.ErrMsg, "active authority required",
			"%s failed, but not because of the authority check: %s", c.action, res.ErrMsg)
	}

	// The same calls with ACTIVE authority still work — a check that refused
	// everything would pass the half of this test above.
	CallMarket(t, ct, "list", []byte(listAt1), nil, victim, "", true, gas, "")
	CallMarket(t, ct, "setRoyalty", []byte(royaltyGrab), nil, victim, "", true, gas, "")
}

// A posting key must not be able to exercise OWNER powers: taking the market
// over, setting the fee to 100%, or arming the unbounded anti-snipe lever
// (audit item 4) that locks a bid and its NFT for good.
func TestFix1209_PostingOnlyCannotActAsTheOwner(t *testing.T) {
	ct := SetupContractTest()
	InitFullSetup(t, ct)

	for _, c := range []struct{ action, payload, what string }{
		{"changeOwner", `{"newOwner":"hive:attacker"}`, "took ownership of the market"},
		{"setFee", `{"feeBps":10000}`, "set the market fee to 100%"},
		{"setAntiSnipeBlocks", `{"antiSnipeBlocks":1000000000000}`, "armed the anti-snipe lock"},
	} {
		res := callPosting(ct, MarketContractID, c.action, c.payload, ownerAddress)
		assert.False(t, res.Success, "a posting-only %s %s: %s", c.action, c.what, res.Ret)
		assert.Contains(t, res.ErrMsg, "active authority required",
			"%s failed, but not because of the authority check: %s", c.action, res.ErrMsg)
	}

	// The owner is unchanged.
	ownerRes, _, _ := CallMarket(t, ct, "getOwner", nil, nil, ownerAddress, "", true, gas, "")
	assert.Equal(t, ownerAddress, ParseOwner(ownerRes), "the owner survived")

	// ACTIVE authority still governs normally.
	CallMarket(t, ct, "setFee", []byte(`{"feeBps":500}`), nil, ownerAddress, "", true, gas, "")
}

// init read msg.caller inline, bypassing getCaller, so on a FRESH deployment a
// posting-only call could have claimed ownership. The live market is already
// initialized, which is the only reason this was not exploitable today.
func TestFix1209_PostingOnlyCannotInitialize(t *testing.T) {
	ct := SetupContractTest()
	InitNft(t, ct)
	payload := fmt.Sprintf(`{"feeBps":0,"feeRecipient":"%s"}`, feeRecipientAddress)
	res := callPosting(ct, MarketContractID, "init", payload, ownerAddress)
	assert.False(t, res.Success, "a posting-only init claimed the market: %s", res.Ret)
	assert.Contains(t, res.ErrMsg, "active authority required",
		"init failed, but not because of the authority check: %s", res.ErrMsg)

	// ACTIVE init still works.
	CallMarket(t, ct, "init", []byte(payload), nil, ownerAddress, "", true, gas, "")
}

// Read-only entrypoints route through neither getCaller nor getOwner, so they
// must keep answering a posting-signed call. This is the regression guard for
// the gate being too wide.
func TestFix1209_ReadsStillWorkWithPostingAuth(t *testing.T) {
	ct := SetupContractTest()
	InitFullSetup(t, ct)
	for _, action := range []string{"getInfo", "isPaused", "getOwner"} {
		res := callPosting(ct, MarketContractID, action, `{}`, ownerAddress)
		assert.True(t, res.Success,
			"read-only %s must still answer a posting-signed call: %s / %s", action, res.Ret, res.ErrMsg)
	}
}
