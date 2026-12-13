package orderbook

import (
	"bufio"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// Event is one parsed replay instruction.
type Event struct {
	Action string // submit | cancel | amend
	Order  Order  // for submit; ID/Price/Qty reused for amend
	Line   int
}

// ParseReplay reads the CSV event format:
//
//	action,id,side,type,tif,price,qty
//	submit,A1,buy,limit,gtc,10050,10
//	submit,B1,sell,market,ioc,,4
//	cancel,A1,,,,,
//	amend,A1,,,,10055,6
//
// Blank lines, #-comments and an optional header row are skipped. Prices
// are integer ticks, quantities integer lots. Every error names its line,
// because a 10,000-row replay file with "invalid input" and no line
// number is a debugging session nobody asked for.
func ParseReplay(r io.Reader) ([]Event, error) {
	var events []Event
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	line := 0
	for sc.Scan() {
		line++
		text := strings.TrimSpace(sc.Text())
		if text == "" || strings.HasPrefix(text, "#") {
			continue
		}
		fields := strings.Split(text, ",")
		for i := range fields {
			fields[i] = strings.TrimSpace(fields[i])
		}
		if fields[0] == "action" {
			continue // header
		}
		if len(fields) != 7 {
			return nil, fmt.Errorf("line %d: want 7 fields, got %d", line, len(fields))
		}
		ev := Event{Action: strings.ToLower(fields[0]), Line: line}
		ev.Order.ID = fields[1]
		if ev.Order.ID == "" {
			return nil, fmt.Errorf("line %d: empty order id", line)
		}
		switch ev.Action {
		case "cancel":
			// id only
		case "amend":
			price, err := parseInt(fields[5])
			if err != nil {
				return nil, fmt.Errorf("line %d: price: %w", line, err)
			}
			qty, err := parseInt(fields[6])
			if err != nil {
				return nil, fmt.Errorf("line %d: qty: %w", line, err)
			}
			ev.Order.Price, ev.Order.Qty = price, qty
		case "submit":
			side, err := ParseSide(strings.ToLower(fields[2]))
			if err != nil {
				return nil, fmt.Errorf("line %d: %w", line, err)
			}
			typ, err := ParseType(strings.ToLower(fields[3]))
			if err != nil {
				return nil, fmt.Errorf("line %d: %w", line, err)
			}
			tif, err := ParseTimeInForce(strings.ToLower(fields[4]))
			if err != nil {
				return nil, fmt.Errorf("line %d: %w", line, err)
			}
			qty, err := parseInt(fields[6])
			if err != nil {
				return nil, fmt.Errorf("line %d: qty: %w", line, err)
			}
			ev.Order.Side, ev.Order.Type, ev.Order.TIF, ev.Order.Qty = side, typ, tif, qty
			if typ == Limit {
				price, err := parseInt(fields[5])
				if err != nil {
					return nil, fmt.Errorf("line %d: price: %w", line, err)
				}
				ev.Order.Price = price
			}
		default:
			return nil, fmt.Errorf("line %d: unknown action %q", line, ev.Action)
		}
		events = append(events, ev)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return events, nil
}

func parseInt(v string) (int64, error) {
	if v == "" {
		return 0, fmt.Errorf("missing value")
	}
	return strconv.ParseInt(v, 10, 64)
}

// Apply runs one event against the book and returns any trades it caused.
func (b *Book) Apply(ev Event) ([]Trade, error) {
	switch ev.Action {
	case "submit":
		o := ev.Order
		return b.Submit(&o)
	case "cancel":
		b.Cancel(ev.Order.ID)
		return nil, nil
	case "amend":
		return b.Amend(ev.Order.ID, ev.Order.Price, ev.Order.Qty)
	}
	return nil, fmt.Errorf("unknown action %q", ev.Action)
}
