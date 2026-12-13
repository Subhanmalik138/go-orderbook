# go-orderbook — Limit Order Book Matching Engine

A price-time priority matching engine in Go, zero dependencies: the core
component of every exchange, built the way exchanges actually build it —
integer ticks, FIFO queues per price level, and a single serialised event
order.

## What it does

- **Order types:** limit and market, with GTC / IOC / FOK time-in-force.
- **Matching:** best price first, then earliest arrival within a level
  (price-time priority). Trades always execute at the maker's price, so
  the incoming order gets any price improvement.
- **Cancel and amend:** shrinking an order at the same price keeps its
  queue priority; changing price or growing size sends it to the back of
  its new level and can cross the book.
- **Market data:** best bid/ask, spread, aggregated depth snapshots, and
  execution stats (trade count, volume, last price, VWAP).
- **Replay CLI:** feed a CSV of order events and get the trade tape plus
  the final book, as text or JSON.

## Design decisions

1. **Integers only.** Prices are ticks and quantities are lots (`int64`)
   end to end — no floats anywhere near matching. `0.1 + 0.2 != 0.3` is a
   curiosity in a calculator and a settlement bug on an exchange. Callers
   choose the tick size (cents, satoshis, …) and scale before submitting.
2. **One mutex, total order.** Every operation serialises through a
   single lock. That is the guarantee a matching engine exists to
   provide: events happen in one agreed sequence, with no interleavings
   to reason about. The concurrency test proves quantity is conserved
   under parallel submission (`go test -race` clean).
3. **FOK is atomic.** A fill-or-kill order first sums the fillable
   quantity across crossing levels; if it cannot fill completely, it
   touches nothing — the book is bit-for-bit unchanged, which the tests
   assert directly.
4. **Order ids are audit keys.** Ids can never be reused, even after a
   cancel or fill, so a trade tape always refers to exactly one order.
   Cancel of an unknown/finished id returns `false` instead of erroring,
   because cancel racing a fill is normal on a real feed.

Data structures: a map from price to a FIFO queue per side, plus a
sorted price slice per side (binary-search insertion) so best price is
O(1) and depth walks in order.

## Run it

```bash
go run ./cmd/orderbook demo
go run ./cmd/orderbook replay events.csv
go run ./cmd/orderbook replay --json --depth 5 events.csv
cat events.csv | go run ./cmd/orderbook replay -
```

Replay format (prices in ticks, quantities in lots):

```csv
action,id,side,type,tif,price,qty
submit,S1,sell,limit,gtc,10050,10
submit,B1,buy,limit,gtc,10052,12
submit,S2,sell,market,ioc,,5
amend,S1,,,,10048,4
cancel,B1,,,,,
```

`demo` output:

```
TRADES
  #1 buy 10 @ 10050  maker=S1 taker=B2
  #2 sell 2 @ 10052  maker=B2 taker=S3
  #3 sell 3 @ 10045  maker=B1 taker=S3
  #4 buy 4 @ 10048  maker=S2 taker=B4
BOOK
STATS trades=4 volume=19 last=10048 vwap=10049.00 open=0
```

Note trade #1: B2 bid 10052 but paid the maker's 10050 — price
improvement. The FOK order in the demo (buy 20 @ 10055) never appears in
the tape: only 8 were fillable at its price, so it was killed whole.

## Use it as a library

```go
book := orderbook.New()
book.Submit(&orderbook.Order{ID: "S1", Side: orderbook.Sell,
    Type: orderbook.Limit, TIF: orderbook.GTC, Price: 10050, Qty: 10})
trades, _ := book.Submit(&orderbook.Order{ID: "B1", Side: orderbook.Buy,
    Type: orderbook.Limit, TIF: orderbook.GTC, Price: 10052, Qty: 4})
// trades[0] = 4 @ 10050, maker S1, taker B1
```

## Tests

```bash
go test ./...
go test -race ./...
```

24 tests covering price/time priority, level sweeps, market/IOC/FOK
semantics (including FOK atomicity), cancel, amend priority rules,
validation and duplicate ids, depth aggregation, VWAP, a never-crossed
invariant, replay parsing with line-numbered errors, and quantity
conservation under concurrent submission.

## Tech stack

Go 1.23, standard library only.

## License

MIT
