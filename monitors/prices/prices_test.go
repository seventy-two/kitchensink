package prices

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/seventy-two/kitchensink/monitor"
	"github.com/seventy-two/kitchensink/monitor/monitortest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	kit   = "V-Color Prism Pro RGB 64GB (2x32GB) DDR4 C18 3600MHz Dual Channel Kit - Chromed"
	kitID = "MEM-VCR-09540"
)

func ldPage(items ...string) string {
	return `<script type="application/ld+json">{"@type":"BreadcrumbList","itemListElement":[]}</script>
<script type="application/ld+json">{"@context":"https://schema.org/","@type":"ItemList","itemListElement":[` + strings.Join(items, ",") + `]}</script>`
}

func ldItem(name, id string, price float64, stock string) string {
	return fmt.Sprintf(`{"@type":"ListItem","item":{"@type":"Product","name":%q,"url":"/x/%s.html","offers":{"@type":"Offer","priceCurrency":"GBP","price":%v,"availability":"https://schema.org/%s"}}}`, name, id, price, stock)
}

// shop is a fake of every site: one category page and eBay's API.
type shop struct {
	mu     sync.Mutex
	page   string
	status int
	hits   int
	new    string // eBay's itemSummaries
	used   string
	filter []string
}

func (s *shop) set(page string, status int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.page, s.status = page, status
}

func (s *shop) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch r.URL.Path {
	case "/identity/v1/oauth2/token":
		fmt.Fprint(w, `{"access_token":"t","expires_in":7200}`)
	case "/buy/browse/v1/item_summary/search":
		f := r.URL.Query().Get("filter")
		s.filter = append(s.filter, f)
		items := s.new
		if !strings.Contains(f, "conditionIds:{1000}") {
			items = s.used
		}
		fmt.Fprintf(w, `{"itemSummaries":[%s]}`, items)
	default:
		s.hits++
		if s.status != 0 {
			w.WriteHeader(s.status)
		}
		fmt.Fprint(w, s.page)
	}
}

func setup(t *testing.T, ebay bool) (*Monitor, *shop, monitor.Env, *time.Time) {
	t.Helper()
	s := &shop{}
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	p := map[string]any{
		"id": "ram", "name": "64GB DDR4", "match": []string{`64 ?gb`, `ddr4`, `3600`, `2 ?x ?32`}, "exclude": []string{"sodimm"},
		"min": 150, "max": 900, "target": 400, "usedUnder": 0.5, "follow": []string{kitID},
		"sources": []map[string]string{{"shop": "Overclockers", "kind": "jsonld", "url": srv.URL + "/ram"}},
	}
	if ebay {
		p["ebay"] = "64gb ddr4 3600"
	}
	raw, err := json.Marshal(map[string]any{
		"products": []any{p},
		"ebay":     map[string]any{"clientId": "a", "clientSecret": "b", "apiURL": srv.URL},
	})
	require.NoError(t, err)
	m, err := New(raw)
	require.NoError(t, err)
	now := time.Date(2026, 12, 26, 20, 0, 0, 0, time.UTC)
	env := monitortest.Env(now)
	env.Now = func() time.Time { return now }
	return m, s, env, &now
}

func poll(t *testing.T, m *Monitor, env monitor.Env) monitor.Result {
	t.Helper()
	r, err := m.Poll(context.Background(), env)
	require.NoError(t, err)
	return r
}

func titles(r monitor.Result) []string {
	var out []string
	for _, e := range r.Events {
		out = append(out, e.Title)
	}
	return out
}

func TestCheapestMatchingInStock(t *testing.T) {
	m, s, env, _ := setup(t, false)
	s.set(ldPage(
		ldItem("Other 32GB (2x16GB) DDR4 3600MHz", "A", 199.99, "InStock"),
		ldItem("Laptop 64GB (2x32GB) DDR4 3600 SODIMM", "B", 210, "InStock"),
		ldItem("Gone 64GB (2x32GB) DDR4 3600MHz", "C", 300, "PreOrder"),
		ldItem("Scam 64GB (2x32GB) DDR4 3600MHz", "D", 20, "InStock"),
		ldItem(kit, kitID, 419.99, "InStock"),
	), 0)
	r := poll(t, m, env)
	assert.Empty(t, r.Events, "over the target, and nothing to compare with yet")
	require.Len(t, r.Summary, 1)
	assert.Equal(t, "£419.99", r.Summary[0].Value)
	assert.Equal(t, "Overclockers", r.Summary[0].Detail)
	rows := r.Blocks[1].Rows
	require.Len(t, rows, 2)
	assert.Equal(t, kit, rows[0][0].Text)
	assert.Equal(t, monitor.ToneAccent, rows[0][0].Tone, "followed")
	assert.Equal(t, "Overclockers, out of stock", rows[1][1].Text)
}

func TestTargetAlertsOnceUntilCheaperOrRearmed(t *testing.T) {
	m, s, env, now := setup(t, false)
	at := func(price float64) []string {
		*now = now.Add(2 * time.Hour)
		s.set(ldPage(ldItem("Kit 64GB (2x32GB) DDR4 3600", "K", price, "InStock")), 0)
		return titles(poll(t, m, env))
	}
	assert.Empty(t, at(420))
	assert.Equal(t, []string{"64GB DDR4 for £399 at Overclockers"}, at(399))
	assert.Empty(t, at(399))
	assert.Empty(t, at(395), "not 2% cheaper")
	assert.Equal(t, []string{"64GB DDR4 for £380 at Overclockers"}, at(380))
	assert.Empty(t, at(450))
	assert.Equal(t, []string{"64GB DDR4 for £399 at Overclockers"}, at(399), "back over the target in between")
}

func TestLowestYet(t *testing.T) {
	m, s, env, now := setup(t, false)
	s.set(ldPage(ldItem("Kit 64GB (2x32GB) DDR4 3600", "K", 500, "InStock")), 0)
	poll(t, m, env)
	*now = now.Add(24 * time.Hour)
	s.set(ldPage(ldItem("Kit 64GB (2x32GB) DDR4 3600", "K", 450, "InStock")), 0)
	r := poll(t, m, env)
	assert.Equal(t, []string{"64GB DDR4: lowest yet, £450"}, titles(r))
	assert.Equal(t, []float64{500, 450}, r.Summary[0].Spark.Points)
	assert.Equal(t, monitor.ToneGood, r.Summary[0].Spark.Tone)
	assert.Equal(t, "£500", r.Blocks[1].Rows[0][3].Text, "what it was")
}

func TestFollowedListing(t *testing.T) {
	m, s, env, now := setup(t, false)
	next := func(page string, status int) []string {
		*now = now.Add(2 * time.Hour)
		s.set(page, status)
		return titles(poll(t, m, env))
	}
	at := func(price float64, stock string) string { return ldPage(ldItem(kit, kitID, price, stock)) }
	assert.Empty(t, next(at(419.99, "InStock"), 0), "first sight")
	assert.Equal(t, []string{"Up to £449.99: " + kit}, next(at(449.99, "InStock"), 0))
	assert.Empty(t, next("", http.StatusForbidden), "not answering isn't out of stock")
	assert.Equal(t, []string{"Out of stock: " + kit}, next(at(449.99, "OutOfStock"), 0))
	assert.Equal(t, []string{"Back in stock at £430: " + kit}, next(at(430, "InStock"), 0))
	assert.Equal(t, []string{"Out of stock: " + kit}, next(ldPage(), 0), "gone from the page")
	assert.Empty(t, next(ldPage(), 0))
}

func TestShopNotAnswering(t *testing.T) {
	m, s, env, now := setup(t, false)
	s.set("", http.StatusForbidden)
	_, err := m.Poll(context.Background(), env)
	assert.ErrorContains(t, err, "no shop answered")

	*now = now.Add(2 * time.Hour)
	s.set(ldPage(ldItem(kit, kitID, 419.99, "InStock")), 0)
	poll(t, m, env)
	*now = now.Add(2 * time.Hour)
	s.set("", http.StatusForbidden)
	r := poll(t, m, env)
	assert.Equal(t, "£419.99", r.Summary[0].Value, "the last prices stand in")
	assert.Equal(t, "Overclockers didn't answer (last read 26 Dec 22:00)", r.Blocks[len(r.Blocks)-1].Text)
	*now = now.Add(48 * time.Hour)
	_, err = m.Poll(context.Background(), env)
	assert.Error(t, err, "but not for ever")
}

func TestTargetsFromClients(t *testing.T) {
	m, s, env, now := setup(t, false)
	s.set(ldPage(ldItem(kit, kitID, 419.99, "InStock")), 0)
	poll(t, m, env)
	act := func(id, text string) error {
		return m.Act(context.Background(), env, monitor.Action{Type: "target", ID: id, Text: text})
	}
	require.NoError(t, act("ram/new", "£430"))
	*now = now.Add(time.Minute)
	r := poll(t, m, env)
	assert.Equal(t, []string{"64GB DDR4 for £419.99 at Overclockers"}, titles(r))
	assert.Equal(t, 1, s.hits, "changing a target doesn't ask the shop again")
	assert.Equal(t, monitor.ToneGood, r.Summary[0].Tone)
	assert.Equal(t, "£430", r.Settings[0].Rows[0][2].Input.Value)

	require.NoError(t, act("ram/new", "cheap"))
	assert.Contains(t, poll(t, m, env).Settings[0].Rows[0][0].Text, "isn't a price")
	require.NoError(t, act("ram/new", ""))
	assert.Empty(t, poll(t, m, env).Events)
	assert.ErrorIs(t, act("nope/new", "1"), monitor.ErrBadAction)
}

func TestEBay(t *testing.T) {
	m, s, env, _ := setup(t, true)
	s.set(ldPage(ldItem(kit, kitID, 419.99, "InStock")), 0)
	item := func(title string, price, post string, percent string, score int) string {
		return fmt.Sprintf(`{"title":%q,"itemWebUrl":"https://www.ebay.co.uk/itm/%s%d?_trk=1","price":{"value":%q,"currency":"GBP"},"seller":{"username":"bob","feedbackPercentage":%q,"feedbackScore":%d},"shippingOptions":[{"shippingCost":{"value":%q,"currency":"GBP"}}]}`,
			title, price, score, price, percent, score, post)
	}
	s.used = strings.Join([]string{
		item("New seller 64GB 2x32GB DDR4 3600", "200", "0", "100", 3),
		item("Bad seller 64GB 2x32GB DDR4 3600", "210", "0", "80", 5000),
		item("Corsair 64GB 2 x 32GB DDR4 3600", "200", "5.80", "99.8", 900),
		item("Over half 64GB 2 x 32GB DDR4 3600", "205", "5.80", "99.8", 900),
	}, ",")
	r := poll(t, m, env)
	assert.Equal(t, []string{"64GB DDR4 for £205.80 at eBay used: bob"}, titles(r))
	assert.Equal(t, "https://www.ebay.co.uk/itm/200900", r.Events[0].URL)
	assert.Equal(t, "£419.99", r.Summary[0].Value, "the chip is for new")
	assert.Len(t, r.Blocks[1].Rows, 2, "used ones over half the new price aren't shown")
	require.Len(t, s.filter, 2)
	assert.Contains(t, s.filter[0], "price:[150..900],priceCurrency:GBP")
}

func TestParseMagento(t *testing.T) {
	base, _ := url.Parse("https://www.awd-it.co.uk/catalogsearch/result/?q=5950x")
	item := func(name, class string) string {
		return `<li class="item product product-item"> <a href="/x" class="product photo product-item-photo"></a>
<a class="product-item-link" href="https://www.awd-it.co.uk/a.html"> ` + name + ` </a>
<span id="p" data-label="Incl.&#x20;Tax" data-price-amount="349.99" data-price-type="finalPrice"></span>
<span data-label="Excl.&#x20;Tax" data-price-amount="291.65833233333"></span>
<div class="stock-status ` + class + `" title="x"></div></li>`
	}
	// The menu's products, written differently, aren't results.
	page := `<a title="Menu" href="/m" class="product-item-link"> Menu </a>` + item("AMD Ryzen 9 5950X &amp; more", "available") + item("Gone", "unavailable")
	got, err := parseMagento(page, base)
	require.NoError(t, err)
	assert.Equal(t, []offer{
		{Title: "AMD Ryzen 9 5950X & more", URL: "https://www.awd-it.co.uk/a.html", Pence: 34999, InStock: true},
		{Title: "Gone", URL: "https://www.awd-it.co.uk/a.html", Pence: 34999},
	}, got)
}

func TestParseAmazon(t *testing.T) {
	base, _ := url.Parse("https://www.amazon.co.uk/s?k=5950x")
	page := `<div data-asin="B0815Y8J9N" data-component-type="s-search-result"><a href="/AMD-Ryzen/dp/B0815Y8J9N/ref=sr_1_1?x"><h2 aria-label="Sponsored Ad - Ryzen 9 5950X" class="a"></h2></a>
<span class="a-price a-text-price"><span class="a-offscreen">£700.00</span></span><span class="a-price" data-a-size="xl" data-a-color="base"><span class="a-offscreen">£1,337.21</span></span></div>
<div data-component-type="s-search-result"><a href="/sspa/click?url=%2FX%2Fdp%2FB000000001%2F"><h2 aria-label="No price"></h2></a></div>`
	got, err := parseAmazon(page, base)
	require.NoError(t, err)
	assert.Equal(t, []offer{{Title: "Ryzen 9 5950X", URL: "https://www.amazon.co.uk/dp/B0815Y8J9N", Pence: 133721, InStock: true}}, got)

	_, err = parseAmazon(`<meta http-equiv="refresh" content="5; URL='/s?bm-verify=AAQ'">`, base)
	assert.ErrorIs(t, err, errBlocked)
}

func TestConfigErrors(t *testing.T) {
	for name, raw := range map[string]string{
		"no products": `{}`,
		"no sources":  `{"products":[{"id":"a","name":"A","match":["a"]}]}`,
		"bad kind":    `{"products":[{"id":"a","name":"A","match":["a"],"sources":[{"shop":"S","kind":"x","url":"http://x"}]}]}`,
		"bad match":   `{"products":[{"id":"a","name":"A","match":["("],"sources":[{"shop":"S","kind":"amazon","url":"http://x"}]}]}`,
		"ebay no key": `{"products":[{"id":"a","name":"A","match":["a"],"ebay":"a"}]}`,
	} {
		_, err := New(json.RawMessage(raw))
		assert.Error(t, err, name)
	}
}
