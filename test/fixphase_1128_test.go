package contract_test

// Fix phase 2026-11-28 (ALL-BUGS-ONE-FILE section 11): magi-market fixes.

import (
	"encoding/json"
	"fmt"
	"testing"

	"vsc-node/lib/test_utils"
	stateEngine "vsc-node/modules/state-processing"

	"github.com/stretchr/testify/assert"
)

// MARKET-ESCROW-DRAIN-DELIST-1 (master row 12, HIGH): the R9 PoC flow
// (pause -> removePaymentToken -> emergencyWithdraw) must now be refused,
// and the victim's cancelOffer must refund the escrow.
func TestFix1128_EscrowDrainViaDelistRefused(t *testing.T) {
	ct := SetupContractTest()
	InitFullSetup(t, ct)
	buyer := "hive:buyer"
	attacker := "hive:attacker"
	MintNft(t, ct, ownerAddress, "1", 10, 100)
	MintAndApproveToken(t, ct, buyer, 5000)
	offer := fmt.Sprintf(`{"nftContract":"%s","tokenId":"1","amount":5,"paymentToken":"%s","pricePerUnit":"1000"}`, NftContractID, TokenID)
	CallMarket(t, ct, "makeOffer", []byte(offer), nil, buyer, "", true, gas, "")
	assert.Equal(t, uint64(5000), QueryTokenBalance(t, ct, MarketContractAddress))

	CallMarket(t, ct, "pause", nil, nil, ownerAddress, "", true, gas, "")
	drain := fmt.Sprintf(`{"tokenType":"token","contract":"%s","amount":"5000","to":"%s"}`, TokenID, attacker)
	CallMarket(t, ct, "removePaymentToken", []byte(fmt.Sprintf(`{"token":"%s"}`, TokenID)), nil, ownerAddress, "", true, gas, "")
	CallMarket(t, ct, "emergencyWithdraw", []byte(drain), nil, ownerAddress, "", false, gas, "ever a payment token")
	assert.Equal(t, uint64(0), QueryTokenBalance(t, ct, attacker), "the attacker got nothing")
	assert.Equal(t, uint64(5000), QueryTokenBalance(t, ct, MarketContractAddress), "the escrow is intact")
	CallMarket(t, ct, "cancelOffer", []byte(`{"offerId":0}`), nil, buyer, "", true, bigGas, "")
	assert.Equal(t, uint64(5000), QueryTokenBalance(t, ct, buyer), "the victim's cancelOffer refunded the escrow")
}

// NEW-GW-3 contract sibling (11.3b): a POSTING-only call cannot spend the
// caller's escrow allowance (it passes the node's caller check: the caller is
// in required_posting_auths).
func TestFix1128_PostingOnlyCallCannotPullTheCallersTokens(t *testing.T) {
	ct := SetupContractTest()
	InitFullSetup(t, ct)
	buyer := "hive:buyer"
	MintNft(t, ct, ownerAddress, "1", 10, 100)
	MintAndApproveToken(t, ct, buyer, 5000)
	offer := fmt.Sprintf(`{"nftContract":"%s","tokenId":"1","amount":5,"paymentToken":"%s","pricePerUnit":"1000"}`, NftContractID, TokenID)
	res := ct.Call(stateEngine.TxVscCallContract{
		Caller: buyer,
		Self: stateEngine.TxSelf{TxId: "posting-offer", BlockId: "05a995bf3a096cb001d6f541f46e6f67394cea62",
			Timestamp: defaultTimestamp, RequiredAuths: []string{}, RequiredPostingAuths: []string{buyer}},
		ContractId: MarketContractID, Action: "makeOffer", Payload: json.RawMessage(offer), RcLimit: 10000,
	})
	assert.False(t, res.Success, "a posting-only makeOffer moved the buyer's tokens: %s", res.Ret)
	assert.Equal(t, uint64(5000), QueryTokenBalance(t, ct, buyer), "the buyer kept every token")
	// The same offer with the buyer's ACTIVE authority still works.
	CallMarket(t, ct, "makeOffer", []byte(offer), nil, buyer, "", true, gas, "")
	assert.Equal(t, uint64(0), QueryTokenBalance(t, ct, buyer))
}

var _ = test_utils.ContractTest{}

// MARKET-ESCROWIN-DECODER-TRUST-1 (master row 117): a fee-on-transfer token
// registered with the magi_token decoder must still book what was RECEIVED.
// Before the fix the decoder shortcut trusted `requested` (1000) while the
// market received 990, so the seller was paid out of other escrows.
func TestFix1128_FeeTokenWithMagiTokenDecoderBooksReceived(t *testing.T) {
	ct := SetupContractTest()
	InitNft(t, ct)
	CallMarket(t, ct, "init", []byte(fmt.Sprintf(`{"feeBps":0,"feeRecipient":"%s"}`, feeRecipientAddress)), nil, ownerAddress, "", true, gas, "")
	CallMarket(t, ct, "addPaymentToken", []byte(fmt.Sprintf(`{"token":"%s","decoder":"magi_token"}`, FeeTokenID)), nil, ownerAddress, "", true, gas, "")
	CallFeeToken(t, ct, "init", []byte(fmt.Sprintf(`{"owner":"%s"}`, ownerAddress)), ownerAddress, true, "")
	seller := ownerAddress
	buyer := "hive:buyer"
	MintNft(t, ct, seller, "1", 1, 1)
	ApproveNftForMarket(t, ct, seller)
	MintFeeToken(t, ct, buyer, 100000)
	listPayload := fmt.Sprintf(`{"nftContract":"%s","tokenId":"1","amount":1,"paymentToken":"%s","pricePerUnit":"1000"}`, NftContractID, FeeTokenID)
	CallMarket(t, ct, "list", []byte(listPayload), nil, seller, "", true, gas, "")
	sellerBefore := QueryFeeTokenBalance(t, ct, seller)
	CallMarket(t, ct, "buy", []byte(`{"listingId":0,"amount":1}`), nil, buyer, "", true, gas, "")
	gain := QueryFeeTokenBalance(t, ct, seller) - sellerBefore
	// received 990, paid out 990 minus the 1% payout fee = 981. Trusting
	// `requested` would pay out 1000 (-> 990 after the fee) from 990 received.
	assert.Equal(t, uint64(981), gain, "seller paid from what the market RECEIVED (990), not the requested 1000")
	assert.Equal(t, uint64(0), QueryFeeTokenBalance(t, ct, MarketContractAddress), "no other escrow paid the difference")
}
