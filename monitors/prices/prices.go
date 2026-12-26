// Package prices tracks what a few things cost across UK shops, such as a
// memory kit or a processor: the cheapest in stock, how that has moved day
// by day, and a notification when one reaches its target. It reads shops'
// ordinary search and category pages a few times a day, and eBay through
// its API. A shop that answers with a browser check is left alone until the
// next check, its last prices standing in for a day and a half.
package prices

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/seventy-two/kitchensink/monitor"
)

func init() {
	monitor.Register("prices", func(c json.RawMessage) (monitor.Monitor, error) { return New(c) })
}

// Config is the monitor's config.
type Config struct {
	Products []Product `json:"products"`
	// EBay adds eBay to products with an EBay search; leave out for none.
	EBay EBay `json:"ebay"`
	// MinFetch is the shortest time between reads of a shop's page however
	// often the monitor polls (changing a target polls at once); default 1h.
	MinFetch monitor.Duration `json:"minFetch"`
}

// Product is something to track.
type Product struct {
	// ID names it in the monitor's state, so keep it once set.
	ID   string `json:"id"`
	Name string `json:"name"`
	// Match are regular expressions a listing's title must all match, and
	// Exclude ones it mustn't match any of, ignoring case.
	Match   []string `json:"match"`
	Exclude []string `json:"exclude"`
	// Min and Max, in pounds, drop listings that can't be the real thing.
	Min float64 `json:"min"`
	Max float64 `json:"max"`
	// Target, in pounds, notifies when the cheapest new one is at or under
	// it. Clients can change it.
	Target float64 `json:"target"`
	// UsedUnder looks for used ones on eBay too, but shows and notifies
	// only those at or under this share of the cheapest new one's price,
	// e.g. 0.5 for half. 0 leaves used ones out.
	UsedUnder float64 `json:"usedUnder"`
	// Follow are parts of the URLs of particular listings to hear about
	// whenever their price moves or they go out of or back into stock.
	Follow  []string `json:"follow"`
	Sources []Source `json:"sources"`
	// EBay is what to search eBay for; empty leaves eBay out.
	EBay string `json:"ebay"`

	match, exclude []*regexp.Regexp
}

// Source is a shop's page listing the product, maybe among others.
type Source struct {
	Shop string `json:"shop"`
	// Kind says how to read it: "jsonld" (a schema.org ItemList), "magento"
	// or "amazon".
	Kind string `json:"kind"`
	URL  string `json:"url"`
}

// Monitor is the price tracker.
type Monitor struct {
	cfg    Config
	ebay   *ebay
	notice string // why the last change couldn't be made
}

// New builds the monitor from its JSON config.
func New(raw json.RawMessage) (*Monitor, error) {
	c := Config{MinFetch: monitor.Duration(time.Hour), EBay: EBay{MinFeedback: 98, MinSales: 100, APIURL: "https://api.ebay.com"}}
	if err := monitor.Decode(raw, &c); err != nil {
		return nil, err
	}
	if len(c.Products) == 0 {
		return nil, fmt.Errorf("prices needs products")
	}
	ids := map[string]bool{}
	for i := range c.Products {
		p := &c.Products[i]
		if p.ID == "" || p.Name == "" || ids[p.ID] || strings.Contains(p.ID, "/") {
			return nil, fmt.Errorf("prices product %d needs a name and an id of its own (no slashes)", i+1)
		}
		ids[p.ID] = true
		if len(p.Match) == 0 {
			return nil, fmt.Errorf("prices product %q needs match", p.ID)
		}
		var err error
		if p.match, err = compile(p.Match); err != nil {
			return nil, fmt.Errorf("prices product %q: %w", p.ID, err)
		}
		if p.exclude, err = compile(p.Exclude); err != nil {
			return nil, fmt.Errorf("prices product %q: %w", p.ID, err)
		}
		if p.EBay != "" && (c.EBay.ClientID == "" || c.EBay.ClientSecret == "") {
			return nil, fmt.Errorf("prices product %q searches eBay, which needs ebay's clientId and clientSecret", p.ID)
		}
		if len(p.Sources) == 0 && p.EBay == "" {
			return nil, fmt.Errorf("prices product %q needs sources", p.ID)
		}
		for _, s := range p.Sources {
			if s.Shop == "" || s.URL == "" || parsers[s.Kind] == nil {
				return nil, fmt.Errorf("prices product %q: a source needs a shop, a url and a kind (jsonld, magento or amazon)", p.ID)
			}
		}
	}
	return &Monitor{cfg: c, ebay: &ebay{cfg: c.EBay}}, nil
}

func compile(exprs []string) ([]*regexp.Regexp, error) {
	var out []*regexp.Regexp
	for _, e := range exprs {
		re, err := regexp.Compile("(?i)" + e)
		if err != nil {
			return nil, err
		}
		out = append(out, re)
	}
	return out, nil
}

// wants reports whether a listing is the product.
func (p Product) wants(o offer) bool {
	if o.Pence < int(p.Min*100) || (p.Max > 0 && o.Pence > int(p.Max*100)) {
		return false
	}
	for _, re := range p.match {
		if !re.MatchString(o.Title) {
			return false
		}
	}
	for _, re := range p.exclude {
		if re.MatchString(o.Title) {
			return false
		}
	}
	return true
}

// State keys.
const (
	readsKey   = "reads"    // the last read of each source, by product/shop
	historyKey = "history"  // each product's cheapest by day
	seenKey    = "seen"     // each listing's price and the one before, by URL
	targetsKey = "targets"  // targets set by clients, by product/new
	alertedKey = "alerted"  // the price last alerted, by product/new or /used
	followKey  = "followed" // followed listings as last seen
)

const (
	// stale is how long a shop's last prices stand in while it won't answer.
	stale = 36 * time.Hour
	// keepDays is how much history is kept, and chartDays how much is drawn.
	keepDays  = 730
	chartDays = 90
	// forget is how long a listing's old price is remembered unseen.
	forget = 60 * 24 * time.Hour
)

// read is a source's last good answer, and whether it has failed since.
type read struct {
	At     time.Time `json:"at"`
	Tried  time.Time `json:"tried"`
	Err    string    `json:"err,omitempty"`
	Offers []offer   `json:"offers"`
}

// day is the cheapest new price seen on a day, in pence.
type day struct {
	Day string `json:"day"`
	New int    `json:"new,omitempty"`
}

type seen struct {
	Pence int       `json:"pence"`
	Was   int       `json:"was,omitempty"` // the price before the last change
	Since time.Time `json:"since,omitzero"`
	Last  time.Time `json:"last"`
}

type followed struct {
	Title   string `json:"title"`
	URL     string `json:"url"`
	Pence   int    `json:"pence"`
	InStock bool   `json:"inStock"`
}

// Act takes "target": ID is product/new, and Text a price
// in pounds, or empty for no alert. Setting one, even unchanged, alerts
// again if it's already met.
func (m *Monitor) Act(_ context.Context, env monitor.Env, a monitor.Action) error {
	if a.Type != "target" {
		return fmt.Errorf("%w: unknown action %q", monitor.ErrBadAction, a.Type)
	}
	id, kind, _ := strings.Cut(a.ID, "/")
	if kind != "new" || !slices.ContainsFunc(m.cfg.Products, func(p Product) bool { return p.ID == id }) {
		return fmt.Errorf("%w: no product %q", monitor.ErrBadAction, a.ID)
	}
	// Clients send changes without waiting to hear back, so a bad price is
	// said in the settings instead.
	m.notice = ""
	pence := 0
	if strings.TrimSpace(a.Text) != "" {
		var ok bool
		if pence, ok = parsePence(a.Text); !ok {
			m.notice = fmt.Sprintf("%q isn't a price; try e.g. 400", a.Text)
			return nil
		}
	}
	targets, alerted := map[string]int{}, map[string]int{}
	if _, err := env.State.Get(targetsKey, &targets); err != nil {
		return err
	}
	if _, err := env.State.Get(alertedKey, &alerted); err != nil {
		return err
	}
	targets[a.ID] = pence
	delete(alerted, a.ID)
	if err := env.State.Set(targetsKey, targets); err != nil {
		return err
	}
	return env.State.Set(alertedKey, alerted)
}

func (m *Monitor) Poll(ctx context.Context, env monitor.Env) (monitor.Result, error) {
	reads, history, sightings := map[string]read{}, map[string][]day{}, map[string]seen{}
	targets, alerted, follows := map[string]int{}, map[string]int{}, map[string]followed{}
	state := []struct {
		key string
		v   any
	}{{readsKey, &reads}, {historyKey, &history}, {seenKey, &sightings}, {targetsKey, &targets}, {alertedKey, &alerted}, {followKey, &follows}}
	for _, s := range state {
		if _, err := env.State.Get(s.key, s.v); err != nil {
			return monitor.Result{}, fmt.Errorf("reading %s: %w", s.key, err)
		}
	}

	now := env.Now()
	res := monitor.Result{SummaryStyle: monitor.SummaryChips, Calm: true}
	chips := monitor.Block{Type: monitor.BlockStats, Chips: true}
	settings := monitor.Block{Type: monitor.BlockTable, Columns: []monitor.Column{
		{Title: "Item", Fill: true}, {Title: "Cheapest", Align: monitor.AlignRight}, {Title: "Alert at"},
	}}
	var tables []monitor.Block
	var trouble []string
	answered := false
	for _, p := range m.cfg.Products {
		offers, fresh, problems := m.gather(ctx, env, p, reads)
		answered = answered || len(problems) < len(p.Sources) || len(offers) > 0
		trouble = append(trouble, problems...)
		slices.SortStableFunc(offers, func(a, b offer) int { return cmp.Compare(a.Pence, b.Pence) })
		for _, o := range offers {
			sightings[o.URL] = sight(sightings[o.URL], o.Pence, now)
		}
		res.Events = append(res.Events, m.follow(p, fresh, follows, now)...)

		newest := cheapest(offers, false)
		most := 0 // for a used one
		if newest != nil {
			most = int(float64(newest.Pence) * p.UsedUnder)
		}
		offers = slices.DeleteFunc(offers, func(o offer) bool { return o.Used && o.Pence > most })
		newest = cheapest(offers, false) // DeleteFunc moved it

		id := p.ID + "/new"
		target, set := targets[id]
		if !set {
			target = int(p.Target * 100)
		}
		price, value := monitor.Cell{Text: "none", Tone: monitor.ToneMuted}, ""
		if newest != nil {
			price = monitor.Cell{Text: pounds(newest.Pence), URL: newest.URL}
		}
		if target > 0 {
			value = pounds(target)
		}
		settings.Rows = append(settings.Rows, []monitor.Cell{
			{Text: p.Name}, price,
			{Text: value, Input: &monitor.Input{Action: "target", ID: id, Value: value, Hint: "e.g. 400"}},
		})
		hit := alert(id, p.Name, "your target is "+pounds(target), newest, target, alerted, now)
		if low := lowest(history[p.ID]); hit == nil && newest != nil && low > 0 && newest.Pence <= low*98/100 {
			hit = &monitor.Event{
				Key: fmt.Sprintf("low/%s/%d", p.ID, newest.Pence), Time: now, URL: newest.URL, Priority: monitor.PriorityNormal,
				Title: fmt.Sprintf("%s: lowest yet, %s", p.Name, pounds(newest.Pence)),
				Body:  fmt.Sprintf("%s at %s. The lowest before was %s.", newest.Title, newest.Shop, pounds(low)),
			}
		}
		if hit != nil {
			res.Events = append(res.Events, *hit)
		}
		if used := cheapest(offers, true); used != nil {
			if hit := alert(p.ID+"/used", p.Name, "the cheapest new is "+pounds(newest.Pence), used, most, alerted, now); hit != nil {
				res.Events = append(res.Events, *hit)
			}
		}
		history[p.ID] = record(history[p.ID], now, newest)

		chip := monitor.Stat{Label: p.Name, Value: "none in stock", Tone: monitor.ToneMuted}
		if newest != nil {
			chip = monitor.Stat{Label: p.Name, Value: pounds(newest.Pence), Detail: newest.Shop, URL: newest.URL}
			if newest.Pence <= target {
				chip.Tone = monitor.ToneGood
			}
		}
		chip.Spark = spark(history[p.ID])
		chips.Stats = append(chips.Stats, chip)
		tables = append(tables, table(p, offers, sightings))
	}
	if !answered {
		return monitor.Result{}, fmt.Errorf("no shop answered: %s", strings.Join(trouble, "; "))
	}
	for u, s := range sightings {
		if now.Sub(s.Last) > forget {
			delete(sightings, u)
		}
	}
	for _, s := range state {
		if s.key == targetsKey {
			continue // only Act changes them
		}
		if err := env.State.Set(s.key, s.v); err != nil {
			return monitor.Result{}, err
		}
	}

	res.Summary = chips.Stats
	res.Blocks = append([]monitor.Block{chips}, tables...)
	if len(trouble) > 0 {
		slices.Sort(trouble)
		res.Blocks = append(res.Blocks, monitor.Block{Type: monitor.BlockText, Text: strings.Join(slices.Compact(trouble), "\n")})
	}
	if m.notice != "" {
		res.Settings = append(res.Settings, monitor.Block{Type: monitor.BlockTable, Columns: []monitor.Column{{}},
			Rows: [][]monitor.Cell{{{Text: "Couldn't do that: " + m.notice, Tone: monitor.ToneBad}}}})
	}
	res.Settings = append(res.Settings, settings)
	return res, nil
}

// gather reads a product's sources that are due and returns its offers from
// them all, those just read (by shop, for the ones that answered), and
// what's wrong with any that didn't.
func (m *Monitor) gather(ctx context.Context, env monitor.Env, p Product, reads map[string]read) (offers []offer, fresh map[string][]offer, problems []string) {
	now := env.Now()
	fresh = map[string][]offer{}
	one := func(shop string, fetch func() ([]offer, error)) {
		key := p.ID + "/" + shop
		r := reads[key]
		if now.Sub(r.Tried) >= time.Duration(m.cfg.MinFetch) {
			r.Tried, r.Err = now, ""
			got, err := fetch()
			if err != nil {
				env.Log.Warn("reading prices", "product", p.ID, "shop", shop, "err", err)
				r.Err = err.Error()
			} else {
				r.At, r.Offers = now, slices.DeleteFunc(got, func(o offer) bool { return !p.wants(o) })
				fresh[shop] = r.Offers
			}
			reads[key] = r
		}
		if r.Err != "" {
			last := "never read"
			if !r.At.IsZero() {
				last = "last read " + r.At.In(london).Format("2 Jan 15:04")
			}
			problems = append(problems, fmt.Sprintf("%s didn't answer (%s)", shop, last))
		}
		if now.Sub(r.At) <= stale {
			offers = append(offers, r.Offers...)
		}
	}
	for _, s := range p.Sources {
		one(s.Shop, func() ([]offer, error) { return readShop(ctx, env.HTTP, s) })
	}
	if p.EBay != "" {
		for _, used := range []bool{false, true} {
			if used && p.UsedUnder == 0 {
				continue
			}
			shop := "eBay"
			if used {
				shop = "eBay used"
			}
			one(shop, func() ([]offer, error) {
				return m.ebay.search(ctx, env.HTTP, now, p.EBay, used, int(p.Min*100), int(p.Max*100))
			})
		}
	}
	return offers, fresh, problems
}

// browser is sent as the User-Agent: these shops refuse anything else.
const browser = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/140.0.0.0 Safari/537.36"

func readShop(ctx context.Context, client *http.Client, s Source) ([]offer, error) {
	base, err := url.Parse(s.URL)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.URL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", browser)
	req.Header.Set("Accept", "text/html,application/xhtml+xml")
	req.Header.Set("Accept-Language", "en-GB,en;q=0.9")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s", resp.Status)
	}
	page, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	got, err := parsers[s.Kind](string(page), base)
	for i := range got {
		got[i].Shop = s.Shop
	}
	return got, err
}

// follow raises an event for each followed listing whose price or stock has
// changed since it was last read. One gone from a page that did answer
// counts as out of stock.
func (m *Monitor) follow(p Product, fresh map[string][]offer, follows map[string]followed, now time.Time) []monitor.Event {
	var out []monitor.Event
	for _, part := range p.Follow {
		key := p.ID + "/" + part
		was, known := follows[key]
		var got *offer
		answered := false // the page it's on
		for _, offers := range fresh {
			for i := range offers {
				if strings.Contains(offers[i].URL, part) {
					got = &offers[i]
				}
				if known && host(offers[i].URL) == host(was.URL) {
					answered = true
				}
			}
		}
		is := was
		switch {
		case got != nil:
			is = followed{Title: got.Title, URL: got.URL, Pence: got.Pence, InStock: got.InStock}
		case known && (answered || emptied(p, fresh, was.URL)):
			is.InStock = false
		default:
			continue
		}
		follows[key] = is
		if !known {
			continue
		}
		title := ""
		switch {
		case was.InStock && !is.InStock:
			title = "Out of stock: " + is.Title
		case !was.InStock && is.InStock:
			title = fmt.Sprintf("Back in stock at %s: %s", pounds(is.Pence), is.Title)
		case is.Pence < was.Pence:
			title = fmt.Sprintf("Down to %s: %s", pounds(is.Pence), is.Title)
		case is.Pence > was.Pence:
			title = fmt.Sprintf("Up to %s: %s", pounds(is.Pence), is.Title)
		default:
			continue
		}
		out = append(out, monitor.Event{
			Key: fmt.Sprintf("follow/%s/%d", key, now.Unix()), Time: now, Title: title,
			Body: "It was " + pounds(was.Pence) + ".", URL: is.URL, Priority: monitor.PriorityHigh,
		})
	}
	return out
}

// emptied reports whether the shop link belongs to answered with none of
// the product at all.
func emptied(p Product, fresh map[string][]offer, link string) bool {
	for _, s := range p.Sources {
		if offers, ok := fresh[s.Shop]; ok && len(offers) == 0 && host(s.URL) == host(link) {
			return true
		}
	}
	return false
}

func host(link string) string {
	u, err := url.Parse(link)
	if err != nil {
		return ""
	}
	return u.Host
}

// alert is the event for o reaching its target, once until it's another 2%
// cheaper, or has been back over the target.
func alert(id, name, why string, o *offer, target int, alerted map[string]int, now time.Time) *monitor.Event {
	if o == nil {
		return nil
	}
	if o.Pence > target {
		delete(alerted, id)
		return nil
	}
	if last, ok := alerted[id]; ok && o.Pence > last*98/100 {
		return nil
	}
	alerted[id] = o.Pence
	return &monitor.Event{
		Key: fmt.Sprintf("target/%s/%d", id, now.Unix()), Time: now, URL: o.URL, Priority: monitor.PriorityHigh,
		Title: fmt.Sprintf("%s for %s at %s", name, pounds(o.Pence), o.Shop),
		Body:  fmt.Sprintf("%s (%s).", o.Title, why),
	}
}

// cheapest is the first in-stock offer, new or used, of offers by price.
func cheapest(offers []offer, used bool) *offer {
	for i, o := range offers {
		if o.InStock && o.Used == used {
			return &offers[i]
		}
	}
	return nil
}

func sight(s seen, pence int, now time.Time) seen {
	if s.Pence != 0 && s.Pence != pence {
		s.Was, s.Since = s.Pence, now
	}
	s.Pence, s.Last = pence, now
	return s
}

// lowest is the cheapest new price on record, or 0.
func lowest(days []day) int {
	low := 0
	for _, d := range days {
		if d.New > 0 && (low == 0 || d.New < low) {
			low = d.New
		}
	}
	return low
}

// record notes today's cheapest price, keeping the day's lowest.
func record(days []day, now time.Time, newest *offer) []day {
	today := now.In(london).Format(time.DateOnly)
	if len(days) == 0 || days[len(days)-1].Day != today {
		days = append(days, day{Day: today})
	}
	d := &days[len(days)-1]
	if newest != nil && (d.New == 0 || newest.Pence < d.New) {
		d.New = newest.Pence
	}
	return days[max(0, len(days)-keepDays):]
}

// spark charts the cheapest new price by day; nil until there are two.
func spark(days []day) *monitor.Spark {
	var pts []float64
	for _, d := range days[max(0, len(days)-chartDays):] {
		if d.New > 0 {
			pts = append(pts, float64(d.New)/100)
		}
	}
	if len(pts) < 2 {
		return nil
	}
	s := &monitor.Spark{Points: pts}
	switch first, last := pts[0], pts[len(pts)-1]; {
	case last < first:
		s.Tone = monitor.ToneGood // cheaper is good news here
	case last > first:
		s.Tone = monitor.ToneBad
	}
	return s
}

// Rows a product's table shows of each sort.
const (
	newRows  = 6
	usedRows = 3
	goneRows = 2
)

// table lists a product's cheapest offers: new, then used, then a few out
// of stock.
func table(p Product, offers []offer, sightings map[string]seen) monitor.Block {
	b := monitor.Block{Type: monitor.BlockTable, Title: p.Name, Columns: []monitor.Column{
		{Title: "Listing", Fill: true}, {Title: "Shop"}, {Title: "Price", Align: monitor.AlignRight}, {Title: "Was", Align: monitor.AlignRight},
	}}
	add := func(limit int, want func(offer) bool) {
		for _, o := range offers {
			if limit == 0 {
				return
			}
			if !want(o) {
				continue
			}
			limit--
			name, price, was := monitor.Cell{Text: o.Title, URL: o.URL}, monitor.Cell{Text: pounds(o.Pence)}, monitor.Cell{}
			if slices.ContainsFunc(p.Follow, func(part string) bool { return strings.Contains(o.URL, part) }) {
				name.Tone = monitor.ToneAccent
			}
			if s := sightings[o.URL]; s.Was > 0 {
				was = monitor.Cell{Text: pounds(s.Was), Tone: monitor.ToneMuted}
				price.Tone = monitor.ToneGood
				if s.Pence > s.Was {
					price.Tone = monitor.ToneBad
				}
			}
			shop := monitor.Cell{Text: o.Shop}
			if !o.InStock {
				shop.Text += ", out of stock"
				name.Tone, shop.Tone, price.Tone = monitor.ToneMuted, monitor.ToneMuted, monitor.ToneMuted
			}
			b.Rows = append(b.Rows, []monitor.Cell{name, shop, price, was})
		}
	}
	add(newRows, func(o offer) bool { return o.InStock && !o.Used })
	add(usedRows, func(o offer) bool { return o.InStock && o.Used })
	add(goneRows, func(o offer) bool { return !o.InStock })
	if len(b.Rows) == 0 {
		b.Rows = [][]monitor.Cell{{{Text: "None found", Tone: monitor.ToneMuted}, {}, {}, {}}}
	}
	return b
}

var london = func() *time.Location {
	l, err := time.LoadLocation("Europe/London")
	if err != nil {
		return time.UTC
	}
	return l
}()
