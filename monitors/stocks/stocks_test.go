package stocks

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/seventy-two/kitchensink/monitor"
	"github.com/seventy-two/kitchensink/monitor/monitortest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var now = time.Date(2026, 10, 10, 19, 0, 0, 0, time.UTC)

// inSession is during the fixture's trading day, Friday 9 October, with
// London and New York both open.
var inSession = time.Date(2026, 10, 9, 15, 30, 0, 0, time.UTC)

func newMonitor(t *testing.T, srv string, extra map[string]any) *Monitor {
	t.Helper()
	chart := monitortest.Serve(t, "testdata/chart.json")
	cfg := map[string]any{"symbols": []string{"AAPL", ".FTSE", "TSLA", "BTC.CM=", "BADSYM"}, "quoteURL": srv, "chartURL": chart.URL}
	for k, v := range extra {
		cfg[k] = v
	}
	raw, _ := json.Marshal(cfg)
	m, err := New(raw)
	require.NoError(t, err)
	return m
}

func TestPollTable(t *testing.T) {
	srv := monitortest.Serve(t, "testdata/quotes.json")
	m := newMonitor(t, srv.URL, nil)
	res, err := m.Poll(context.Background(), monitortest.Env(now))
	require.NoError(t, err)

	q, _ := url.ParseQuery(srv.Requests()[0].Query)
	assert.Equal(t, "AAPL|.FTSE|TSLA|BTC.CM=|BADSYM", q.Get("symbols"))

	require.Len(t, res.Blocks, 1)
	b := res.Blocks[0]
	assert.True(t, b.Chips)
	var labels []string
	for _, v := range b.Views {
		labels = append(labels, v.Label)
	}
	assert.Equal(t, []string{"Today", "1W", "1M"}, labels)
	assert.Equal(t, b.Views[0].Stats, b.Stats, "today's for clients without views")
	// Unknown symbols are dropped and the rest sorted by the day's move.
	day := b.Views[0].Stats
	require.Len(t, day, 4)
	assert.Equal(t, []string{"TSLA", "FTSE 100", "Bitcoin/USD Coin Metrics", "AAPL"}, statLabels(day))
	aapl := day[3]
	assert.Equal(t, "336.64 USD", aapl.Detail)
	assert.Equal(t, "-1.11%", aapl.Value)
	assert.Equal(t, monitor.ToneBad, aapl.Tone)
	assert.Equal(t, "https://www.cnbc.com/quotes/AAPL", aapl.URL)
	assert.Empty(t, res.Events, "no move reaches the default 5%")
}

// openQuotes is the quotes fixture with every market in its regular
// session, saved to a temporary file.
func openQuotes(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("testdata/quotes.json")
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "quotes.json")
	require.NoError(t, os.WriteFile(path, []byte(strings.ReplaceAll(string(b), `"POST_MKT"`, `"REG_MKT"`)), 0o600))
	return path
}

func TestMoveEvents(t *testing.T) {
	srv := monitortest.Serve(t, openQuotes(t))
	m := newMonitor(t, srv.URL, map[string]any{"movePct": 1})
	res, err := m.Poll(context.Background(), monitortest.Env(inSession))
	require.NoError(t, err)

	// TSLA +2.05% passes 2%; the FTSE +1.06% and AAPL -1.11% pass 1%.
	assert.ElementsMatch(t, []string{
		"move:AAPL:2026-10-09:down1",
		"move:.FTSE:2026-10-09:up1",
		"move:TSLA:2026-10-09:up2",
	}, monitortest.Keys(res.Events))
	for _, e := range res.Events {
		switch e.Key {
		case "move:TSLA:2026-10-09:up2":
			assert.Equal(t, "TSLA up 2.05% today", e.Title)
			assert.Equal(t, "382.70 USD (+7.70)", e.Body)
			assert.Equal(t, monitor.PriorityHigh, e.Priority, "two steps is high priority")
		case "move:.FTSE:2026-10-09:up1":
			assert.Equal(t, "FTSE 100 up 1.06% today", e.Title, "indices use their name")
			assert.Equal(t, monitor.PriorityNormal, e.Priority)
		}
	}

	off := newMonitor(t, srv.URL, map[string]any{"movePct": 0})
	res, err = off.Poll(context.Background(), monitortest.Env(inSession))
	require.NoError(t, err)
	assert.Empty(t, res.Events)

	held := newMonitor(t, srv.URL, map[string]any{"movePct": 1, "holdings": []string{"tsla"}})
	res, err = held.Poll(context.Background(), monitortest.Env(inSession))
	require.NoError(t, err)
	assert.Equal(t, []string{"move:TSLA:2026-10-09:up2"}, monitortest.Keys(res.Events), "only holdings notify")
}

func TestMovesOnlyInTheSession(t *testing.T) {
	// AAPL and TSLA have closed; the FTSE is open.
	srv := monitortest.Serve(t, "testdata/quotes.json")
	m := newMonitor(t, srv.URL, map[string]any{"movePct": 1})
	res, err := m.Poll(context.Background(), monitortest.Env(inSession))
	require.NoError(t, err)
	assert.Equal(t, []string{"move:.FTSE:2026-10-09:up1"}, monitortest.Keys(res.Events))
}

func TestMovesOnlyFromToday(t *testing.T) {
	// Early on a later morning CNBC has sent an old day's quotes marked as
	// in session: their moves aren't today's, so they don't notify.
	srv := monitortest.Serve(t, openQuotes(t))
	m := newMonitor(t, srv.URL, map[string]any{"movePct": 1})
	res, err := m.Poll(context.Background(), monitortest.Env(time.Date(2026, 10, 13, 6, 34, 0, 0, time.UTC)))
	require.NoError(t, err)
	assert.Empty(t, res.Events)
}

func TestMovesStayUpToDate(t *testing.T) {
	path := openQuotes(t)
	srv := monitortest.Serve(t, path)
	m := newMonitor(t, srv.URL, map[string]any{"movePct": 1, "holdings": []string{"tsla"}})
	env := monitortest.Env(inSession)
	res, err := m.Poll(context.Background(), env)
	require.NoError(t, err)
	var news, updates []monitor.Event
	for _, e := range res.Events {
		if e.Update {
			updates = append(updates, e)
		} else {
			news = append(news, e)
		}
	}
	require.Equal(t, []string{"move:TSLA:2026-10-09:up2"}, monitortest.Keys(news))
	assert.Empty(t, updates, "a move just raised needs no update")

	// Still up 2.05%: the event again (which the engine drops as a repeat)
	// and its update, saying the same, so changing nothing.
	res, err = m.Poll(context.Background(), env)
	require.NoError(t, err)
	require.Len(t, res.Events, 2)
	assert.False(t, res.Events[0].Update)
	assert.True(t, res.Events[1].Update)
	assert.Equal(t, "TSLA up 2.05% today", res.Events[1].Title)
	assert.False(t, res.Events[1].Quiet)

	// Later TSLA has fallen back to +0.50%: the event ends, so clients
	// drop it, and isn't sent again while it stays back.
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	fallen := []byte(strings.Replace(strings.Replace(string(b), `"+2.05%"`, `"+0.50%"`, 1), `"+7.70"`, `"+1.90"`, 1))
	srv.Reply(http.StatusOK, fallen)
	res, err = m.Poll(context.Background(), env)
	require.NoError(t, err)
	require.Len(t, res.Events, 1)
	e := res.Events[0]
	assert.True(t, e.Update)
	assert.Equal(t, "move:TSLA:2026-10-09:up2", e.Key)
	assert.Equal(t, "TSLA up 0.50% today", e.Title)
	assert.Equal(t, inSession, e.Until, "ended")
	assert.False(t, e.Quiet)
	res, err = m.Poll(context.Background(), env)
	require.NoError(t, err)
	assert.Empty(t, res.Events)

	// Back up past 2%: it shows again.
	srv.Reply(http.StatusOK, b)
	res, err = m.Poll(context.Background(), env)
	require.NoError(t, err)
	var back []monitor.Event
	for _, e := range res.Events {
		if e.Update {
			back = append(back, e)
		}
	}
	require.Len(t, back, 1)
	assert.Equal(t, "TSLA up 2.05% today", back[0].Title)
	assert.Equal(t, inSession.Add(revived), back[0].Until)

	// The next day's first poll forgets it.
	next := monitortest.Env(inSession.AddDate(0, 0, 3))
	next.State = env.State
	_, err = m.Poll(context.Background(), next)
	require.NoError(t, err)
	var moves map[string]notedMove
	_, err = env.State.Get(movesKey, &moves)
	require.NoError(t, err)
	assert.Empty(t, moves)
}

func TestHigherMovesReplaceLower(t *testing.T) {
	path := openQuotes(t)
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	srv := monitortest.Serve(t, path)
	srv.Reply(http.StatusOK, []byte(strings.Replace(string(b), `"+2.05%"`, `"+1.50%"`, 1)))
	m := newMonitor(t, srv.URL, map[string]any{"movePct": 1, "holdings": []string{"tsla"}})
	env := monitortest.Env(inSession)
	res, err := m.Poll(context.Background(), env)
	require.NoError(t, err)
	require.Equal(t, []string{"move:TSLA:2026-10-09:up1"}, monitortest.Keys(res.Events))

	// Up 2.05%: the new level notifies and the old one's event ends now.
	srv.Reply(http.StatusOK, b)
	res, err = m.Poll(context.Background(), env)
	require.NoError(t, err)
	require.Len(t, res.Events, 2)
	assert.Equal(t, "move:TSLA:2026-10-09:up2", res.Events[0].Key)
	assert.False(t, res.Events[0].Update)
	assert.Equal(t, monitor.Event{Key: "move:TSLA:2026-10-09:up1", Update: true, Title: "TSLA up 2.05% today",
		Body: "382.70 USD (+7.70)", Until: inSession}, res.Events[1])

	// And it's forgotten: only the new one is kept up to date.
	res, err = m.Poll(context.Background(), env)
	require.NoError(t, err)
	assert.Equal(t, []string{"move:TSLA:2026-10-09:up2", "move:TSLA:2026-10-09:up2"}, monitortest.Keys(res.Events))

	// Slipping back to 1.50%, under 2% but past the first level, it stays.
	srv.Reply(http.StatusOK, []byte(strings.Replace(string(b), `"+2.05%"`, `"+1.50%"`, 1)))
	res, err = m.Poll(context.Background(), env)
	require.NoError(t, err)
	require.Equal(t, []string{"move:TSLA:2026-10-09:up2"}, monitortest.Keys(res.Events))
	assert.Equal(t, "TSLA up 1.50% today", res.Events[0].Title)
	assert.True(t, res.Events[0].Until.IsZero(), "still shown")

	// Under 1%, it goes.
	srv.Reply(http.StatusOK, []byte(strings.Replace(string(b), `"+2.05%"`, `"+0.50%"`, 1)))
	res, err = m.Poll(context.Background(), env)
	require.NoError(t, err)
	require.Len(t, res.Events, 1)
	assert.Equal(t, inSession, res.Events[0].Until)
}

func TestMovesHoveringAtTheLevelStay(t *testing.T) {
	path := openQuotes(t)
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	srv := monitortest.Serve(t, path)
	m := newMonitor(t, srv.URL, map[string]any{"movePct": 2, "holdings": []string{"tsla"}})
	env := monitortest.Env(inSession)
	res, err := m.Poll(context.Background(), env)
	require.NoError(t, err)
	require.Equal(t, []string{"move:TSLA:2026-10-09:up2"}, monitortest.Keys(res.Events))

	at := func(pct string) []monitor.Event {
		srv.Reply(http.StatusOK, []byte(strings.Replace(string(b), `"+2.05%"`, pct, 1)))
		res, err := m.Poll(context.Background(), env)
		require.NoError(t, err)
		return res.Events
	}
	// Just under 2%: still shown, not ended, so its return can't look new.
	evs := at(`"+1.90%"`)
	require.Len(t, evs, 1)
	assert.True(t, evs[0].Update)
	assert.True(t, evs[0].Until.IsZero(), "still shown")
	// Back past it: the repeat (dropped by the engine) and an update, no revival.
	evs = at(`"+2.05%"`)
	require.Len(t, evs, 2)
	assert.True(t, evs[1].Until.IsZero())
	// Under two thirds of the level (1.33%), it ends.
	evs = at(`"+1.20%"`)
	require.Len(t, evs, 1)
	assert.Equal(t, inSession, evs[0].Until)
}

func TestTargetsNotifyOncePerCrossing(t *testing.T) {
	srv := monitortest.Serve(t, "testdata/quotes.json")
	m := newMonitor(t, srv.URL, map[string]any{
		"targets": map[string]any{
			"AAPL": map[string]any{"above": 300, "below": 330},
			"TSLA": map[string]any{"above": 400},
		},
	})
	env := monitortest.Env(now)

	res, err := m.Poll(context.Background(), env)
	require.NoError(t, err)
	// AAPL at 336.64 is above 300; nothing else is past its target.
	require.Len(t, res.Events, 1)
	assert.Equal(t, "AAPL is above 300", res.Events[0].Title)
	assert.Equal(t, monitor.PriorityHigh, res.Events[0].Priority)

	res, err = m.Poll(context.Background(), env)
	require.NoError(t, err)
	assert.Empty(t, res.Events, "still above: no repeat")

	// It drops below 330 (crossing the below target and leaving 300's
	// "above" set), then recovers: the above target fires again.
	body := quotesWithAAPL(t, "320.00")
	srv.Reply(http.StatusOK, body)
	env.Now = func() time.Time { return now.Add(time.Hour) }
	res, err = m.Poll(context.Background(), env)
	require.NoError(t, err)
	require.Len(t, res.Events, 1)
	assert.Equal(t, "AAPL is below 330", res.Events[0].Title)
}

func quotesWithAAPL(t *testing.T, last string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/quotes.json")
	require.NoError(t, err)
	var raw map[string]map[string][]map[string]any
	require.NoError(t, json.Unmarshal(b, &raw))
	for _, q := range raw["FormattedQuoteResult"]["FormattedQuote"] {
		if q["symbol"] == "AAPL" {
			q["last"] = last
		}
	}
	b, _ = json.Marshal(raw)
	return b
}

func TestPollErrors(t *testing.T) {
	srv := monitortest.Serve(t, "testdata/quotes.json")
	m := newMonitor(t, srv.URL, nil)

	srv.Reply(http.StatusForbidden, []byte("<HTML>Access Denied</HTML>"))
	_, err := m.Poll(context.Background(), monitortest.Env(now))
	assert.ErrorContains(t, err, "403")

	srv.Reply(http.StatusOK, []byte(`{"FormattedQuoteResult":{"FormattedQuote":[{"symbol":"NOPE","code":1}]}}`))
	_, err = m.Poll(context.Background(), monitortest.Env(now))
	assert.ErrorContains(t, err, "no quotes")
}

func TestNewNeedsSymbols(t *testing.T) {
	_, err := New(json.RawMessage(`{}`))
	assert.Error(t, err)
	_, err = New(json.RawMessage(`{"symbols":["AAPL"],"typo":1}`))
	assert.Error(t, err, "unknown fields are rejected")
}

func TestParse(t *testing.T) {
	v, ok := parseNumber("10,552.05")
	assert.True(t, ok)
	assert.Equal(t, 10552.05, v)
	v, ok = parsePct("UNCH")
	assert.True(t, ok)
	assert.Zero(t, v)
	v, ok = parsePct("-1.11%")
	assert.True(t, ok)
	assert.Equal(t, -1.11, v)
	_, ok = parsePct("")
	assert.False(t, ok)
}

func TestFormatPct(t *testing.T) {
	assert.Equal(t, "+5.48%", formatPct("+5.4756%"))
	assert.Equal(t, "-1.06%", formatPct("-1.06%"))
	assert.Equal(t, "UNCH", formatPct("UNCH"))
	assert.Equal(t, "", formatPct(""))
}

func TestSummary(t *testing.T) {
	srv := monitortest.Serve(t, "testdata/quotes.json")
	res, err := newMonitor(t, srv.URL, map[string]any{"symbols": []string{"AAPL"}}).Poll(context.Background(), monitortest.Env(now))
	require.NoError(t, err)
	var got []string
	for _, s := range res.Summary {
		got = append(got, s.Label+" "+s.Value)
	}
	assert.Equal(t, []string{"TSLA +2.05%", "AAPL -1.11%", "FTSE 100 +1.06%", "Bitcoin/USD Coin Metrics +0.91%"}, got,
		"the biggest moves either way")
	assert.Equal(t, monitor.ToneBad, res.Summary[1].Tone)
	assert.Empty(t, res.Summary[1].Detail, "chips leave out the price")
	assert.Equal(t, monitor.SummaryChips, res.SummaryStyle)
}

func TestHoldings(t *testing.T) {
	srv := monitortest.Serve(t, "testdata/quotes.json")
	m := newMonitor(t, srv.URL, map[string]any{"symbols": []string{"AAPL", "TSLA"}, "holdings": []string{".FTSE", "aapl", "NVDA"}})
	res, err := m.Poll(context.Background(), monitortest.Env(now))
	require.NoError(t, err)

	assert.Equal(t, []string{"FTSE 100", "AAPL", "TSLA", "Bitcoin/USD Coin Metrics"}, statLabels(res.Blocks[0].Stats),
		"holdings first, largest first, then the biggest risers")

	var summary []string
	for _, s := range res.Summary {
		summary = append(summary, s.Label)
	}
	assert.Equal(t, []string{"FTSE 100", "AAPL", "TSLA", "Bitcoin/USD Coin Metrics"}, summary, "every quote, in the table's order")
	assert.Contains(t, srv.Requests()[0].Query, "NVDA", "holdings are watched even when not in symbols")
}

func TestWeekChange(t *testing.T) {
	quotes := monitortest.Serve(t, "testdata/quotes.json")
	chart := monitortest.Serve(t, "testdata/chart.json")
	m := newMonitor(t, quotes.URL, map[string]any{"chartURL": chart.URL})
	env := monitortest.Env(now) // Saturday 10 October

	res, err := m.Poll(context.Background(), env)
	require.NoError(t, err)
	aapl := viewStat(t, res, "1W", "AAPL")
	// Against Friday 2 October's close of 200, the last on or before a
	// week ago; the out-of-order bar for 1 October doesn't count.
	assert.Equal(t, "+68.32%", aapl.Value)
	assert.Equal(t, monitor.ToneGood, aapl.Tone)
	fetched := len(weekRequests(chart))
	assert.Equal(t, 8, fetched, "per quoted symbol, one for the week's close and one for the month's chart")
	assert.Contains(t, chart.Requests()[0].Query, "getQuoteChartData")

	// The closes are kept for the day.
	_, err = m.Poll(context.Background(), env)
	require.NoError(t, err)
	assert.Len(t, weekRequests(chart), fetched, "no refetch the same day")
	next := env
	next.Now = func() time.Time { return now.Add(24 * time.Hour) }
	_, err = m.Poll(context.Background(), next)
	require.NoError(t, err)
	assert.Len(t, weekRequests(chart), 2*fetched, "fetched again the next day")
}

// weekRequests are the chart requests for the 1w column, leaving out the
// chips' intraday ones.
func weekRequests(chart *monitortest.Fixture) []monitortest.Request {
	var out []monitortest.Request
	for _, r := range chart.Requests() {
		if !strings.Contains(r.Query, "%221D%22") && !strings.Contains(r.Query, "%225D%22") {
			out = append(out, r)
		}
	}
	return out
}

func TestWeekChangeUnavailable(t *testing.T) {
	quotes := monitortest.Serve(t, "testdata/quotes.json")
	chart := monitortest.Serve(t, "testdata/chart.json")
	chart.Reply(http.StatusForbidden, []byte("Access Denied"))
	m := newMonitor(t, quotes.URL, map[string]any{"chartURL": chart.URL})
	env := monitortest.Env(now)
	res, err := m.Poll(context.Background(), env)
	require.NoError(t, err, "the quotes still show")
	for _, st := range res.Blocks[0].Views[1].Stats {
		assert.Empty(t, st.Value)
	}
	// Each range was tried, and nothing was kept, so the next poll tries
	// again; the month's chart waits a while.
	tries := len(weekRequests(chart))
	assert.Equal(t, 4*len(chartRanges)+4, tries)
	_, err = m.Poll(context.Background(), env)
	require.NoError(t, err)
	assert.Len(t, weekRequests(chart), tries+4*len(chartRanges))
}

func TestWeekChangeFallsBack(t *testing.T) {
	// The first range comes back empty, as CNBC's sometimes does; the next
	// has the closes.
	quotes := monitortest.Serve(t, "testdata/quotes.json")
	full, _ := os.ReadFile("testdata/chart.json")
	chart := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Query().Get("variables"), `"1M"`) {
			w.Write([]byte(`{"data":{"chartData":{"priceBars":[]}}}`))
			return
		}
		w.Write(full)
	}))
	t.Cleanup(chart.Close)
	m := newMonitor(t, quotes.URL, map[string]any{"chartURL": chart.URL})
	res, err := m.Poll(context.Background(), monitortest.Env(now))
	require.NoError(t, err)
	assert.Equal(t, "+68.32%", viewStat(t, res, "1W", "AAPL").Value)
}

// statLabels lists stats' labels, for compact assertions.
func statLabels(stats []monitor.Stat) []string {
	var out []string
	for _, s := range stats {
		out = append(out, s.Label)
	}
	return out
}

// viewStat finds a symbol's stat in a view of the watchlist's charts.
func viewStat(t *testing.T, res monitor.Result, view, label string) monitor.Stat {
	t.Helper()
	for _, v := range res.Blocks[len(res.Blocks)-1].Views {
		if v.Label != view {
			continue
		}
		for _, s := range v.Stats {
			if s.Label == label {
				return s
			}
		}
	}
	t.Fatalf("no %s in %s", label, view)
	return monitor.Stat{}
}

func TestCloseOnOrBefore(t *testing.T) {
	closes := []dailyClose{{"20261005", 3}, {"20261001", 1}, {"20261002", 2}}
	c, ok := closeOnOrBefore(closes, "20261004")
	assert.True(t, ok)
	assert.Equal(t, 2.0, c)
	_, ok = closeOnOrBefore(closes, "20260930")
	assert.False(t, ok, "nothing that early")
}

func TestOddMove(t *testing.T) {
	q := quote{Last: "157.08", PrevClose: "150.89", ChangePct: "+4.10%"}
	_, _, odd := oddMove(q)
	assert.False(t, odd)
	q.ChangePct = "-2.89%"
	got, want, odd := oddMove(q)
	assert.True(t, odd)
	assert.Equal(t, -2.89, got)
	assert.InDelta(t, 4.10, want, 0.01)
	_, _, odd = oddMove(quote{Last: "1", ChangePct: "+50%"})
	assert.False(t, odd, "no previous close")
}

func TestFixPence(t *testing.T) {
	// SPX5-GB as CNBC sent it on 23 Nov 2026: pence, labelled GBP.
	q := quote{Symbol: "SPX5-GB", Last: "55,673.14", Change: "+1,812.14", ChangePct: "+3.36%", PrevClose: "53,861.00", CurrencyCode: "GBP"}
	fixPence(&q)
	assert.Equal(t, "556.73", q.Last)
	assert.Equal(t, "+18.12", q.Change)
	assert.Equal(t, "538.61", q.PrevClose)
	assert.Equal(t, "+3.36%", q.ChangePct)
	v, ok := pounds(97*556.73, q, 1.3)
	assert.True(t, ok)
	assert.InDelta(t, 54003, v, 1)

	// Left alone: a sensible pounds price, pence labelled as such, and
	// anything not London-listed (the FTSE is in the thousands).
	for _, q := range []quote{
		{Symbol: "SPX5-GB", Last: "554.30", Change: "+15.69", CurrencyCode: "GBP"},
		{Symbol: "BP.-GB", Last: "545.60", Change: "-4.20", CurrencyCode: "GBp"},
		{Symbol: ".FTSE", Last: "10,473.23", Change: "+127.00", CurrencyCode: "GBP"},
	} {
		want := q
		fixPence(&q)
		assert.Equal(t, want, q)
	}
	q = quote{Symbol: "X-GB", Last: "1,500.00", Change: "-20.00", CurrencyCode: "GBP"}
	fixPence(&q)
	assert.Equal(t, "-0.20", q.Change)
}

func TestDropWeekendExt(t *testing.T) {
	// AMD as CNBC sent it on Sunday 6 Dec 2026: a Saturday "pre-market"
	// print, its change taken from Thursday's close.
	q := quote{Symbol: "AMD", Last: "451.14", MarketStatus: "POST_MKT"}
	q.Extended = &extQuote{Type: "PRE_MKT", Last: "386.61", LastTime: "2026-12-05", Change: "-103.82", ChangePct: "-21.17%"}
	dropWeekendExt(&q)
	assert.NotNil(t, q.Extended, "still a symbol with extended trading")
	assert.Empty(t, q.Extended.ChangePct)
	assert.Empty(t, q.Extended.Last)
	_, _, ok := extMove(q, chipSpark{spark: &monitor.Spark{Ext: []float64{441, 441}}})
	assert.False(t, ok, "no AH tag")

	// Friday's after-hours stays.
	q.Extended.Last, q.Extended.LastTime, q.Extended.ChangePct = "441.10", "2026-12-04", "-2.23%"
	dropWeekendExt(&q)
	assert.Equal(t, "-2.23%", q.Extended.ChangePct)
}
