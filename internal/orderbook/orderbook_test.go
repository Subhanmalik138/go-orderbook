package orderbook

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
)

func limit(id string, side Side, price, qty int64) *Order {
	return &Order{ID: id, Side: side, Type: Limit, TIF: GTC, Price: price, Qty: qty}
}

func mustSubmit(t *testing.T, b *Book, o *Order) []Trade {
	t.Helper()
	trades, err := b.Submit(o)
	if err != nil {
		t.Fatalf("submit %s: %v", o.ID, err)
	}
	return trades
}

func TestRestingOrderDoesNotTrade(t *testing.T) {
	b := New()
	if tr := mustSubmit(t, b, limit("B1", Buy, 100, 5)); len(tr) != 0 {
		t.Fatalf("want no trades, got %v", tr)
	}
	if b.BestBid() != 100 || b.BestAsk() != 0 {
		t.Fatalf("bid=%d ask=%d", b.BestBid(), b.BestAsk())
	}
	if _, ok := b.Spread(); ok {
		t.Fatal("spread should be absent with one side empty")
	}
}

func TestExactCrossTradesAtMakerPrice(t *testing.T) {
	b := New()
	mustSubmit(t, b, limit("S1", Sell, 100, 5))
	// Buyer willing to pay 105 still trades at the maker's 100.
	tr := mustSubmit(t, b, limit("B1", Buy, 105, 5))
	if len(tr) != 1 || tr[0].Price != 100 || tr[0].Qty != 5 ||
		tr[0].MakerID != "S1" || tr[0].TakerID != "B1" || tr[0].TakerSide != "buy" {
		t.Fatalf("bad trade %+v", tr)
	}
	if b.Stats().Open != 0 {
		t.Fatal("both orders should be gone")
	}
}

func TestPricePriorityBeatsTime(t *testing.T) {
	b := New()
	mustSubmit(t, b, limit("S-early-expensive", Sell, 102, 5))
	mustSubmit(t, b, limit("S-late-cheap", Sell, 101, 5))
	tr := mustSubmit(t, b, limit("B1", Buy, 102, 5))
	if len(tr) != 1 || tr[0].MakerID != "S-late-cheap" {
		t.Fatalf("cheaper ask must fill first: %+v", tr)
	}
}

func TestTimePriorityWithinLevel(t *testing.T) {
	b := New()
	mustSubmit(t, b, limit("S1", Sell, 100, 3))
	mustSubmit(t, b, limit("S2", Sell, 100, 3))
	tr := mustSubmit(t, b, limit("B1", Buy, 100, 4))
	if len(tr) != 2 || tr[0].MakerID != "S1" || tr[0].Qty != 3 ||
		tr[1].MakerID != "S2" || tr[1].Qty != 1 {
		t.Fatalf("FIFO violated: %+v", tr)
	}
	open, ok := b.Open("S2")
	if !ok || open.Remaining != 2 {
		t.Fatalf("S2 remaining = %+v ok=%v", open, ok)
	}
}

func TestPartialFillRestsRemainder(t *testing.T) {
	b := New()
	mustSubmit(t, b, limit("S1", Sell, 100, 3))
	buy := limit("B1", Buy, 100, 10)
	tr := mustSubmit(t, b, buy)
	if len(tr) != 1 || tr[0].Qty != 3 || buy.Remaining != 7 {
		t.Fatalf("trades=%+v remaining=%d", tr, buy.Remaining)
	}
	if b.BestBid() != 100 {
		t.Fatalf("remainder should rest as bid, best=%d", b.BestBid())
	}
}

func TestSweepMultipleLevels(t *testing.T) {
	b := New()
	mustSubmit(t, b, limit("S1", Sell, 100, 2))
	mustSubmit(t, b, limit("S2", Sell, 101, 2))
	mustSubmit(t, b, limit("S3", Sell, 103, 2))
	tr := mustSubmit(t, b, limit("B1", Buy, 101, 10))
	if len(tr) != 2 || tr[0].Price != 100 || tr[1].Price != 101 {
		t.Fatalf("sweep wrong: %+v", tr)
	}
	if b.BestAsk() != 103 || b.BestBid() != 101 {
		t.Fatalf("ask=%d bid=%d", b.BestAsk(), b.BestBid())
	}
	if spread, ok := b.Spread(); !ok || spread != 2 {
		t.Fatalf("spread=%d ok=%v", spread, ok)
	}
}

func TestMarketOrderWalksBookAndNeverRests(t *testing.T) {
	b := New()
	mustSubmit(t, b, limit("S1", Sell, 100, 2))
	mustSubmit(t, b, limit("S2", Sell, 105, 2))
	mkt := &Order{ID: "M1", Side: Buy, Type: Market, Qty: 10}
	tr := mustSubmit(t, b, mkt)
	if len(tr) != 2 || mkt.Remaining != 0 {
		t.Fatalf("trades=%+v remaining=%d", tr, mkt.Remaining)
	}
	if b.BestBid() != 0 {
		t.Fatal("market remainder must not rest")
	}
}

func TestMarketSellHitsHighestBidFirst(t *testing.T) {
	b := New()
	mustSubmit(t, b, limit("B1", Buy, 99, 2))
	mustSubmit(t, b, limit("B2", Buy, 101, 2))
	tr := mustSubmit(t, b, &Order{ID: "M1", Side: Sell, Type: Market, Qty: 3})
	if len(tr) != 2 || tr[0].MakerID != "B2" || tr[0].Price != 101 || tr[1].MakerID != "B1" {
		t.Fatalf("bad walk: %+v", tr)
	}
}

func TestIOCRemainderCancelled(t *testing.T) {
	b := New()
	mustSubmit(t, b, limit("S1", Sell, 100, 2))
	ioc := limit("B1", Buy, 100, 5)
	ioc.TIF = IOC
	tr := mustSubmit(t, b, ioc)
	if len(tr) != 1 || tr[0].Qty != 2 || ioc.Remaining != 0 {
		t.Fatalf("trades=%+v remaining=%d", tr, ioc.Remaining)
	}
	if b.BestBid() != 0 {
		t.Fatal("IOC remainder rested")
	}
}

func TestFOKRejectedLeavesBookUntouched(t *testing.T) {
	b := New()
	mustSubmit(t, b, limit("S1", Sell, 100, 2))
	mustSubmit(t, b, limit("S2", Sell, 101, 2))
	fok := limit("B1", Buy, 100, 5) // only 2 fillable at <=100
	fok.TIF = FOK
	tr := mustSubmit(t, b, fok)
	if len(tr) != 0 {
		t.Fatalf("FOK must not partially fill: %+v", tr)
	}
	bids, asks := b.Depth(0)
	if len(bids) != 0 || len(asks) != 2 || asks[0].Qty != 2 || asks[1].Qty != 2 {
		t.Fatalf("book mutated by rejected FOK: bids=%v asks=%v", bids, asks)
	}
	if b.Stats().Trades != 0 {
		t.Fatal("rejected FOK recorded trades")
	}
}

func TestFOKFillsAcrossLevels(t *testing.T) {
	b := New()
	mustSubmit(t, b, limit("S1", Sell, 100, 2))
	mustSubmit(t, b, limit("S2", Sell, 101, 3))
	fok := limit("B1", Buy, 101, 5)
	fok.TIF = FOK
	tr := mustSubmit(t, b, fok)
	if len(tr) != 2 || b.Stats().Volume != 5 {
		t.Fatalf("trades=%+v volume=%d", tr, b.Stats().Volume)
	}
}

func TestCancel(t *testing.T) {
	b := New()
	mustSubmit(t, b, limit("B1", Buy, 100, 5))
	mustSubmit(t, b, limit("B2", Buy, 100, 5))
	if !b.Cancel("B1") {
		t.Fatal("cancel of live order failed")
	}
	if b.Cancel("B1") || b.Cancel("nope") {
		t.Fatal("cancel of dead/unknown order reported success")
	}
	_, asks := b.Depth(0)
	_ = asks
	bids, _ := b.Depth(0)
	if len(bids) != 1 || bids[0].Qty != 5 || bids[0].Orders != 1 {
		t.Fatalf("depth after cancel: %+v", bids)
	}
}

func TestAmendShrinkKeepsPriority(t *testing.T) {
	b := New()
	mustSubmit(t, b, limit("S1", Sell, 100, 5))
	mustSubmit(t, b, limit("S2", Sell, 100, 5))
	if _, err := b.Amend("S1", 100, 2); err != nil {
		t.Fatal(err)
	}
	tr := mustSubmit(t, b, limit("B1", Buy, 100, 2))
	if len(tr) != 1 || tr[0].MakerID != "S1" {
		t.Fatalf("shrunk order lost priority: %+v", tr)
	}
}

func TestAmendGrowLosesPriority(t *testing.T) {
	b := New()
	mustSubmit(t, b, limit("S1", Sell, 100, 5))
	mustSubmit(t, b, limit("S2", Sell, 100, 5))
	if _, err := b.Amend("S1", 100, 9); err != nil {
		t.Fatal(err)
	}
	tr := mustSubmit(t, b, limit("B1", Buy, 100, 5))
	if len(tr) != 1 || tr[0].MakerID != "S2" {
		t.Fatalf("grown order kept priority: %+v", tr)
	}
}

func TestAmendPriceCanCross(t *testing.T) {
	b := New()
	mustSubmit(t, b, limit("B1", Buy, 100, 5))
	mustSubmit(t, b, limit("S1", Sell, 105, 5))
	tr, err := b.Amend("S1", 100, 5)
	if err != nil || len(tr) != 1 || tr[0].Price != 100 || tr[0].MakerID != "B1" {
		t.Fatalf("trades=%+v err=%v", tr, err)
	}
}

func TestAmendErrors(t *testing.T) {
	b := New()
	if _, err := b.Amend("ghost", 100, 1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
	mustSubmit(t, b, limit("B1", Buy, 100, 5))
	if _, err := b.Amend("B1", 0, 1); !errors.Is(err, ErrInvalid) {
		t.Fatalf("want ErrInvalid, got %v", err)
	}
	if _, err := b.Amend("B1", 100, 0); !errors.Is(err, ErrInvalid) {
		t.Fatalf("want ErrInvalid, got %v", err)
	}
}

func TestValidationAndDuplicateIDs(t *testing.T) {
	b := New()
	for _, o := range []*Order{
		{ID: "", Side: Buy, Type: Limit, Price: 100, Qty: 1},
		{ID: "X", Side: Buy, Type: Limit, Price: 100, Qty: 0},
		{ID: "X", Side: Buy, Type: Limit, Price: 0, Qty: 1},
		{ID: "X", Side: Buy, Type: Limit, Price: -5, Qty: 1},
	} {
		if _, err := b.Submit(o); !errors.Is(err, ErrInvalid) {
			t.Fatalf("order %+v: want ErrInvalid, got %v", o, err)
		}
	}
	mustSubmit(t, b, limit("B1", Buy, 100, 1))
	if _, err := b.Submit(limit("B1", Buy, 100, 1)); !errors.Is(err, ErrDuplicateID) {
		t.Fatalf("want ErrDuplicateID, got %v", err)
	}
	// Even a finished id cannot be reused: ids are audit keys.
	b.Cancel("B1")
	if _, err := b.Submit(limit("B1", Buy, 100, 1)); !errors.Is(err, ErrDuplicateID) {
		t.Fatalf("reused cancelled id: got %v", err)
	}
}

func TestDepthAggregationAndLimit(t *testing.T) {
	b := New()
	mustSubmit(t, b, limit("B1", Buy, 100, 3))
	mustSubmit(t, b, limit("B2", Buy, 100, 4))
	mustSubmit(t, b, limit("B3", Buy, 99, 1))
	mustSubmit(t, b, limit("S1", Sell, 102, 2))
	mustSubmit(t, b, limit("S2", Sell, 103, 2))
	bids, asks := b.Depth(1)
	if len(bids) != 1 || bids[0] != (Level{Price: 100, Qty: 7, Orders: 2}) {
		t.Fatalf("bids=%+v", bids)
	}
	if len(asks) != 1 || asks[0].Price != 102 {
		t.Fatalf("asks=%+v", asks)
	}
	bids, asks = b.Depth(0)
	if len(bids) != 2 || len(asks) != 2 || bids[1].Price != 99 || asks[1].Price != 103 {
		t.Fatalf("full depth bids=%+v asks=%+v", bids, asks)
	}
}

func TestStatsVWAP(t *testing.T) {
	b := New()
	mustSubmit(t, b, limit("S1", Sell, 100, 3))
	mustSubmit(t, b, limit("S2", Sell, 110, 1))
	mustSubmit(t, b, &Order{ID: "M1", Side: Buy, Type: Market, Qty: 4})
	s := b.Stats()
	// (3*100 + 1*110) / 4 = 102.5
	if s.Trades != 2 || s.Volume != 4 || s.LastPrice != 110 || s.VWAP != 102.5 {
		t.Fatalf("stats=%+v", s)
	}
}

func TestBookNeverCrossed(t *testing.T) {
	b := New()
	events := []struct {
		id    string
		side  Side
		price int64
		qty   int64
	}{
		{"B1", Buy, 100, 5}, {"S1", Sell, 103, 5}, {"B2", Buy, 102, 5},
		{"S2", Sell, 101, 3}, {"B3", Buy, 105, 1}, {"S3", Sell, 99, 10},
	}
	for _, e := range events {
		mustSubmit(t, b, limit(e.id, e.side, e.price, e.qty))
		if bid, ask := b.BestBid(), b.BestAsk(); bid != 0 && ask != 0 && bid >= ask {
			t.Fatalf("crossed book after %s: bid=%d ask=%d", e.id, bid, ask)
		}
	}
}

func TestParseReplayAndApply(t *testing.T) {
	csv := "# comment\n" +
		"action,id,side,type,tif,price,qty\n" +
		"submit,S1,sell,limit,gtc,100,10\n" +
		"\n" +
		"submit,B1,buy,market,ioc,,4\n" +
		"amend,S1,,,,99,6\n" +
		"cancel,S1,,,,,\n"
	events, err := ParseReplay(strings.NewReader(csv))
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 4 {
		t.Fatalf("events=%d", len(events))
	}
	b := New()
	var trades []Trade
	for _, ev := range events {
		tr, err := b.Apply(ev)
		if err != nil {
			t.Fatalf("line %d: %v", ev.Line, err)
		}
		trades = append(trades, tr...)
	}
	if len(trades) != 1 || trades[0].Qty != 4 || trades[0].Price != 100 {
		t.Fatalf("trades=%+v", trades)
	}
	if b.Stats().Open != 0 {
		t.Fatal("book should be empty after cancel")
	}
}

func TestParseReplayErrorsNameTheLine(t *testing.T) {
	cases := []string{
		"submit,B1,buy,limit,gtc,100\n",      // too few fields
		"submit,,buy,limit,gtc,100,5\n",      // empty id
		"submit,B1,hold,limit,gtc,100,5\n",   // bad side
		"submit,B1,buy,stop,gtc,100,5\n",     // bad type
		"submit,B1,buy,limit,day,100,5\n",    // bad tif
		"submit,B1,buy,limit,gtc,10.5,5\n",   // float price rejected
		"submit,B1,buy,limit,gtc,100,five\n", // bad qty
		"explode,B1,,,,,\n",                  // bad action
		"submit,S1,sell,limit,gtc,100,5\namend,S1,,,,x,1\n",
	}
	for _, c := range cases {
		_, err := ParseReplay(strings.NewReader(c))
		if err == nil || !strings.Contains(err.Error(), "line ") {
			t.Fatalf("input %q: err=%v", c, err)
		}
	}
}

func TestParsers(t *testing.T) {
	if s, _ := ParseSide("SELL"); s != Sell {
		t.Fatal("ParseSide SELL")
	}
	if _, err := ParseSide("hold"); err == nil {
		t.Fatal("ParseSide should reject hold")
	}
	if ty, _ := ParseType("market"); ty != Market {
		t.Fatal("ParseType market")
	}
	if tif, _ := ParseTimeInForce(""); tif != GTC {
		t.Fatal("empty tif defaults to GTC")
	}
	if _, err := ParseTimeInForce("day"); err == nil {
		t.Fatal("ParseTimeInForce should reject day")
	}
}

// Concurrent submitters must never create or destroy quantity: every lot
// either trades or rests, and total bought equals total sold.
func TestConcurrentSubmitsConserveQuantity(t *testing.T) {
	b := New()
	const n = 200
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(2)
		go func(i int) {
			defer wg.Done()
			_, _ = b.Submit(limit(fmt.Sprintf("B%d", i), Buy, 100, 1))
		}(i)
		go func(i int) {
			defer wg.Done()
			_, _ = b.Submit(limit(fmt.Sprintf("S%d", i), Sell, 100, 1))
		}(i)
	}
	wg.Wait()
	s := b.Stats()
	if s.Volume != n || s.Open != 0 {
		t.Fatalf("volume=%d open=%d, want %d/0", s.Volume, s.Open, n)
	}
}
