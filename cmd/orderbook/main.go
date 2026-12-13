// Command orderbook replays order events through the matching engine and
// prints the trade tape plus the final book.
//
//	orderbook demo                 built-in scenario
//	orderbook replay events.csv    replay a CSV file ("-" for stdin)
//	orderbook replay --json --depth 5 events.csv
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/Subhanmalik138/go-orderbook/internal/orderbook"
)

const demoCSV = `action,id,side,type,tif,price,qty
submit,S1,sell,limit,gtc,10050,10
submit,S2,sell,limit,gtc,10055,10
submit,B1,buy,limit,gtc,10045,8
submit,B2,buy,limit,gtc,10052,12
submit,S3,sell,market,ioc,,5
submit,B3,buy,limit,fok,10055,20
cancel,B1,,,,,
amend,S2,,,,10048,4
submit,B4,buy,limit,ioc,10048,4
`

type report struct {
	Trades []orderbook.Trade `json:"trades"`
	Bids   []orderbook.Level `json:"bids"`
	Asks   []orderbook.Level `json:"asks"`
	Stats  orderbook.Stats   `json:"stats"`
}

func run(events []orderbook.Event, depth int) (report, error) {
	book := orderbook.New()
	rep := report{Trades: []orderbook.Trade{}}
	for _, ev := range events {
		trades, err := book.Apply(ev)
		if err != nil {
			return rep, fmt.Errorf("line %d: %w", ev.Line, err)
		}
		rep.Trades = append(rep.Trades, trades...)
	}
	rep.Bids, rep.Asks = book.Depth(depth)
	if rep.Bids == nil {
		rep.Bids = []orderbook.Level{}
	}
	if rep.Asks == nil {
		rep.Asks = []orderbook.Level{}
	}
	rep.Stats = book.Stats()
	return rep, nil
}

func printText(rep report) {
	fmt.Println("TRADES")
	if len(rep.Trades) == 0 {
		fmt.Println("  (none)")
	}
	for _, t := range rep.Trades {
		fmt.Printf("  #%d %s %d @ %d  maker=%s taker=%s\n",
			t.Seq, t.TakerSide, t.Qty, t.Price, t.MakerID, t.TakerID)
	}
	fmt.Println("BOOK")
	for i := len(rep.Asks) - 1; i >= 0; i-- {
		l := rep.Asks[i]
		fmt.Printf("  ask %d x %d (%d orders)\n", l.Price, l.Qty, l.Orders)
	}
	for _, l := range rep.Bids {
		fmt.Printf("  bid %d x %d (%d orders)\n", l.Price, l.Qty, l.Orders)
	}
	s := rep.Stats
	fmt.Printf("STATS trades=%d volume=%d last=%d vwap=%.2f open=%d\n",
		s.Trades, s.Volume, s.LastPrice, s.VWAP, s.Open)
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: orderbook demo [--json] [--depth N]")
	fmt.Fprintln(os.Stderr, "       orderbook replay [--json] [--depth N] <events.csv|->")
}

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	cmd := os.Args[1]
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "emit JSON")
	depth := fs.Int("depth", 10, "book levels per side (0 = all)")
	if err := fs.Parse(os.Args[2:]); err != nil {
		os.Exit(2)
	}

	var src io.Reader
	switch cmd {
	case "demo":
		src = strings.NewReader(demoCSV)
	case "replay":
		if fs.NArg() != 1 {
			usage()
			os.Exit(2)
		}
		if fs.Arg(0) == "-" {
			src = os.Stdin
		} else {
			f, err := os.Open(fs.Arg(0))
			if err != nil {
				fmt.Fprintln(os.Stderr, "orderbook:", err)
				os.Exit(2)
			}
			defer f.Close()
			src = f
		}
	default:
		usage()
		os.Exit(2)
	}

	events, err := orderbook.ParseReplay(src)
	if err != nil {
		fmt.Fprintln(os.Stderr, "orderbook:", err)
		os.Exit(2)
	}
	rep, err := run(events, *depth)
	if err != nil {
		fmt.Fprintln(os.Stderr, "orderbook:", err)
		os.Exit(2)
	}
	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(rep)
		return
	}
	printText(rep)
}
