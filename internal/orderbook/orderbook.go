// Package orderbook implements a price-time priority limit order book
// matching engine: the core of every exchange.
//
// Prices and quantities are integers (ticks / lots) end to end. Floating
// point has no place in a matching engine: 0.1+0.2 != 0.3 is a fine
// curiosity in a calculator and a settlement bug on an exchange. Callers
// pick the tick size (e.g. cents) and scale before submitting.
package orderbook

import (
	"errors"
	"fmt"
	"sort"
	"sync"
)

// Side is the direction of an order.
type Side int

const (
	Buy Side = iota
	Sell
)

func (s Side) String() string {
	if s == Buy {
		return "buy"
	}
	return "sell"
}

// Opposite returns the other side of the book.
func (s Side) Opposite() Side {
	if s == Buy {
		return Sell
	}
	return Buy
}

// ParseSide converts "buy"/"sell" (also "b"/"s") to a Side.
func ParseSide(v string) (Side, error) {
	switch v {
	case "buy", "b", "BUY", "B":
		return Buy, nil
	case "sell", "s", "SELL", "S":
		return Sell, nil
	}
	return Buy, fmt.Errorf("invalid side %q", v)
}

// Type distinguishes limit from market orders.
type Type int

const (
	Limit Type = iota
	Market
)

func (t Type) String() string {
	if t == Limit {
		return "limit"
	}
	return "market"
}

// ParseType converts "limit"/"market" to a Type.
func ParseType(v string) (Type, error) {
	switch v {
	case "limit", "LIMIT":
		return Limit, nil
	case "market", "MARKET":
		return Market, nil
	}
	return Limit, fmt.Errorf("invalid type %q", v)
}

// TimeInForce controls what happens to an unfilled remainder.
type TimeInForce int

const (
	// GTC rests any unfilled remainder on the book.
	GTC TimeInForce = iota
	// IOC fills what it can immediately and cancels the rest.
	IOC
	// FOK fills the whole quantity immediately or nothing at all.
	FOK
)

func (t TimeInForce) String() string {
	switch t {
	case IOC:
		return "ioc"
	case FOK:
		return "fok"
	}
	return "gtc"
}

// ParseTimeInForce converts "gtc"/"ioc"/"fok" to a TimeInForce.
func ParseTimeInForce(v string) (TimeInForce, error) {
	switch v {
	case "gtc", "GTC", "":
		return GTC, nil
	case "ioc", "IOC":
		return IOC, nil
	case "fok", "FOK":
		return FOK, nil
	}
	return GTC, fmt.Errorf("invalid time-in-force %q", v)
}

// Order is a single instruction to buy or sell. Price is in ticks and is
// ignored for market orders. Qty is in lots.
type Order struct {
	ID        string
	Side      Side
	Type      Type
	TIF       TimeInForce
	Price     int64
	Qty       int64
	Remaining int64 // set by Submit; equals Qty before any fill
	Seq       int64 // arrival sequence, assigned by Submit
}

// Trade is one execution between a resting (maker) order and the incoming
// (taker) order that crossed it. Price is always the maker's price: the
// taker gets price improvement, never the other way round.
type Trade struct {
	Seq       int64  `json:"seq"`
	Price     int64  `json:"price"`
	Qty       int64  `json:"qty"`
	MakerID   string `json:"maker_id"`
	TakerID   string `json:"taker_id"`
	TakerSide string `json:"taker_side"`
}

// Level is one aggregated price level in a depth snapshot.
type Level struct {
	Price  int64 `json:"price"`
	Qty    int64 `json:"qty"`
	Orders int   `json:"orders"`
}

// Stats summarises everything the book has executed.
type Stats struct {
	Trades    int64   `json:"trades"`
	Volume    int64   `json:"volume"`
	LastPrice int64   `json:"last_price"`
	VWAP      float64 `json:"vwap"`
	Open      int     `json:"open_orders"`
}

var (
	ErrDuplicateID = errors.New("duplicate order id")
	ErrNotFound    = errors.New("order not found")
	ErrInvalid     = errors.New("invalid order")
)

// level is a FIFO queue of resting orders at one price. Time priority is
// simply queue position, so no timestamps are needed anywhere.
type level struct {
	price int64
	queue []*Order
	total int64
}

// Book is a thread-safe matching engine for one instrument. A single mutex
// serialises every operation, which is exactly the guarantee an exchange
// wants: a total order of events, no interleavings to reason about.
type Book struct {
	mu       sync.Mutex
	bids     map[int64]*level
	asks     map[int64]*level
	bidPx    []int64 // ascending; best bid is the last element
	askPx    []int64 // ascending; best ask is the first element
	live     map[string]*Order
	seen     map[string]bool
	seq      int64
	tradeSeq int64
	trades   int64
	volume   int64
	notional int64 // sum(price*qty), for VWAP
	lastPx   int64
}

// New returns an empty book.
func New() *Book {
	return &Book{
		bids: make(map[int64]*level),
		asks: make(map[int64]*level),
		live: make(map[string]*Order),
		seen: make(map[string]bool),
	}
}

func (b *Book) sideMaps(s Side) (map[int64]*level, *[]int64) {
	if s == Buy {
		return b.bids, &b.bidPx
	}
	return b.asks, &b.askPx
}

// insertPrice keeps the price slice sorted with binary search.
func insertPrice(px *[]int64, price int64) {
	i := sort.Search(len(*px), func(i int) bool { return (*px)[i] >= price })
	if i < len(*px) && (*px)[i] == price {
		return
	}
	*px = append(*px, 0)
	copy((*px)[i+1:], (*px)[i:])
	(*px)[i] = price
}

func removePrice(px *[]int64, price int64) {
	i := sort.Search(len(*px), func(i int) bool { return (*px)[i] >= price })
	if i < len(*px) && (*px)[i] == price {
		*px = append((*px)[:i], (*px)[i+1:]...)
	}
}

// crosses reports whether an incoming order may trade at makerPrice.
func crosses(o *Order, makerPrice int64) bool {
	if o.Type == Market {
		return true
	}
	if o.Side == Buy {
		return o.Price >= makerPrice
	}
	return o.Price <= makerPrice
}

// fillable sums the quantity an order could execute against right now.
// FOK orders check this before touching anything, so a rejected FOK
// leaves the book bit-for-bit unchanged.
func (b *Book) fillable(o *Order) int64 {
	var total int64
	if o.Side == Buy {
		for _, px := range b.askPx {
			if !crosses(o, px) {
				break
			}
			total += b.asks[px].total
			if total >= o.Qty {
				return total
			}
		}
	} else {
		for i := len(b.bidPx) - 1; i >= 0; i-- {
			px := b.bidPx[i]
			if !crosses(o, px) {
				break
			}
			total += b.bids[px].total
			if total >= o.Qty {
				return total
			}
		}
	}
	return total
}

// match executes o against the opposite side until it is filled or no
// longer crosses. Caller holds the lock.
func (b *Book) match(o *Order) []Trade {
	var out []Trade
	oppLevels, oppPx := b.sideMaps(o.Side.Opposite())
	for o.Remaining > 0 && len(*oppPx) > 0 {
		best := (*oppPx)[0]
		if o.Side == Sell {
			best = (*oppPx)[len(*oppPx)-1]
		}
		if !crosses(o, best) {
			break
		}
		lvl := oppLevels[best]
		maker := lvl.queue[0]
		qty := min64(o.Remaining, maker.Remaining)
		o.Remaining -= qty
		maker.Remaining -= qty
		lvl.total -= qty
		b.tradeSeq++
		b.trades++
		b.volume += qty
		b.notional += best * qty
		b.lastPx = best
		out = append(out, Trade{
			Seq: b.tradeSeq, Price: best, Qty: qty,
			MakerID: maker.ID, TakerID: o.ID, TakerSide: o.Side.String(),
		})
		if maker.Remaining == 0 {
			lvl.queue = lvl.queue[1:]
			delete(b.live, maker.ID)
			if len(lvl.queue) == 0 {
				delete(oppLevels, best)
				removePrice(oppPx, best)
			}
		}
	}
	return out
}

func min64(a, b int64) int64 {
	if a < b {
		return a
	}
	return b
}

// rest parks an unfilled GTC limit remainder on its own side.
func (b *Book) rest(o *Order) {
	levels, px := b.sideMaps(o.Side)
	lvl, ok := levels[o.Price]
	if !ok {
		lvl = &level{price: o.Price}
		levels[o.Price] = lvl
		insertPrice(px, o.Price)
	}
	lvl.queue = append(lvl.queue, o)
	lvl.total += o.Remaining
	b.live[o.ID] = o
}

// unbook removes a resting order from its level. Caller holds the lock.
func (b *Book) unbook(o *Order) {
	levels, px := b.sideMaps(o.Side)
	lvl := levels[o.Price]
	for i, q := range lvl.queue {
		if q == o {
			lvl.queue = append(lvl.queue[:i], lvl.queue[i+1:]...)
			break
		}
	}
	lvl.total -= o.Remaining
	if len(lvl.queue) == 0 {
		delete(levels, o.Price)
		removePrice(px, o.Price)
	}
	delete(b.live, o.ID)
}

// Submit validates and processes one order, returning its executions.
// A rejected FOK returns no trades and no error: it simply did not trade,
// which the caller sees from the empty slice and the untouched book.
func (b *Book) Submit(o *Order) ([]Trade, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if o.ID == "" || o.Qty <= 0 {
		return nil, fmt.Errorf("%w: id and positive qty required", ErrInvalid)
	}
	if o.Type == Limit && o.Price <= 0 {
		return nil, fmt.Errorf("%w: limit price must be positive", ErrInvalid)
	}
	if b.seen[o.ID] {
		return nil, fmt.Errorf("%w: %s", ErrDuplicateID, o.ID)
	}
	b.seen[o.ID] = true
	b.seq++
	o.Seq = b.seq
	o.Remaining = o.Qty

	if o.TIF == FOK && b.fillable(o) < o.Qty {
		o.Remaining = 0 // killed, nothing executed
		return nil, nil
	}
	trades := b.match(o)
	if o.Remaining > 0 && o.Type == Limit && o.TIF == GTC {
		b.rest(o)
	} else if o.Remaining > 0 {
		o.Remaining = 0 // IOC / market remainder is cancelled
	}
	return trades, nil
}

// Cancel removes a resting order. It reports false for unknown or
// already-finished ids rather than erroring: on a real feed, cancel
// racing a fill is normal, not exceptional.
func (b *Book) Cancel(id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	o, ok := b.live[id]
	if !ok {
		return false
	}
	b.unbook(o)
	o.Remaining = 0
	return true
}

// Amend changes a resting order's price and remaining quantity.
// Shrinking at the same price keeps queue priority (nobody behind you is
// harmed); any price change or size increase sends the order to the back
// of its new level and may cross the book, returning trades.
func (b *Book) Amend(id string, newPrice, newRemaining int64) ([]Trade, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	o, ok := b.live[id]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	if newPrice <= 0 || newRemaining <= 0 {
		return nil, fmt.Errorf("%w: price and qty must be positive", ErrInvalid)
	}
	if newPrice == o.Price && newRemaining <= o.Remaining {
		levels, _ := b.sideMaps(o.Side)
		levels[o.Price].total -= o.Remaining - newRemaining
		o.Remaining = newRemaining
		return nil, nil
	}
	b.unbook(o)
	o.Price = newPrice
	o.Remaining = newRemaining
	b.seq++
	o.Seq = b.seq
	trades := b.match(o)
	if o.Remaining > 0 {
		b.rest(o)
	}
	return trades, nil
}

// BestBid returns the highest bid price, or 0 when that side is empty.
func (b *Book) BestBid() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.bidPx) == 0 {
		return 0
	}
	return b.bidPx[len(b.bidPx)-1]
}

// BestAsk returns the lowest ask price, or 0 when that side is empty.
func (b *Book) BestAsk() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.askPx) == 0 {
		return 0
	}
	return b.askPx[0]
}

// Spread is best ask minus best bid; ok is false unless both sides exist.
// A resting book can never be crossed, so a present spread is >= 1 tick.
func (b *Book) Spread() (spread int64, ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.bidPx) == 0 || len(b.askPx) == 0 {
		return 0, false
	}
	return b.askPx[0] - b.bidPx[len(b.bidPx)-1], true
}

// Depth returns up to n aggregated levels per side, best first.
// n <= 0 means every level.
func (b *Book) Depth(n int) (bids, asks []Level) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for i := len(b.bidPx) - 1; i >= 0 && (n <= 0 || len(bids) < n); i-- {
		lvl := b.bids[b.bidPx[i]]
		bids = append(bids, Level{Price: lvl.price, Qty: lvl.total, Orders: len(lvl.queue)})
	}
	for _, px := range b.askPx {
		if n > 0 && len(asks) >= n {
			break
		}
		lvl := b.asks[px]
		asks = append(asks, Level{Price: lvl.price, Qty: lvl.total, Orders: len(lvl.queue)})
	}
	return bids, asks
}

// Open returns a snapshot copy of one resting order.
func (b *Book) Open(id string) (Order, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	o, ok := b.live[id]
	if !ok {
		return Order{}, false
	}
	return *o, true
}

// Stats returns execution totals including VWAP over all trades.
func (b *Book) Stats() Stats {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := Stats{Trades: b.trades, Volume: b.volume, LastPrice: b.lastPx, Open: len(b.live)}
	if b.volume > 0 {
		s.VWAP = float64(b.notional) / float64(b.volume)
	}
	return s
}
