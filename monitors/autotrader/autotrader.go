// Package autotrader watches AutoTrader UK searches and notifies newly
// listed cars. Several searches are merged, so a want that one search can't
// say (any car with auto hold, plus every Mazda3 whatever its mileage) is a
// list of searches.
package autotrader

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/seventy-two/kitchensink/monitor"
)

func init() {
	monitor.Register("autotrader", func(c json.RawMessage) (monitor.Monitor, error) { return New(c) })
}

const (
	gatewayURL = "https://www.autotrader.co.uk/at-gateway?opname=SearchResultsListingsGridQuery"
	siteURL    = "https://www.autotrader.co.uk"
	userAgent  = "Mozilla/5.0 (X11; Linux x86_64; rv:143.0) Gecko/20100101 Firefox/143.0"
	// baselineKey records which searches the first check ran (see
	// signature). Adverts found by the first check of a set of searches
	// are logged quietly, since they aren't new; changing the searches
	// starts again. It replaced "baselined", which held true.
	baselineKey = "baselinedFor"
	// seenKey records when each advert was first and last in the results.
	seenKey = "seen"
)

// recent is how long after an advert first turns up the panel is shown;
// with none that new, it's left off the dashboard. forget is how long an
// advert is remembered after it was last in the results.
const (
	recent = 7 * 24 * time.Hour
	forget = 60 * 24 * time.Hour
)

// sighting is when an advert was first and last in the results. First is
// zero for adverts already there when this was first recorded, whose age
// isn't known.
type sighting struct {
	First time.Time `json:"first"`
	Last  time.Time `json:"last"`
}

// listingsQuery asks for only the fields the monitor needs.
const listingsQuery = `query SearchResultsListingsGridQuery($filters: [FilterInput!]!, $channel: Channel!, $page: Int, $sortBy: SearchResultsSort, $listingType: [ListingType!], $searchId: String!, $featureFlags: [FeatureFlag]) {
  searchResults(input: {facets: [], filters: $filters, channel: $channel, page: $page, sortBy: $sortBy, listingType: $listingType, searchId: $searchId, featureFlags: $featureFlags}) {
    listings { ... on SearchListing { type advertId title subTitle attentionGrabber price vehicleLocation sellerType images badges { type displayText } } }
  }
}`

// Config is the monitor's config.
type Config struct {
	// SearchURL is a search results page URL copied from the site, e.g.
	// https://www.autotrader.co.uk/car-search?make=Mazda&model=Mazda3&postcode=...
	SearchURL string `json:"searchURL"`
	// Searches are more search page URLs; adverts from all of them are
	// listed together.
	Searches []string `json:"searches"`
	// Postcode, if set, is added to every search that has none (it gives
	// each advert's distance).
	Postcode string `json:"postcode"`
	// Subtitle, if set, replaces the panel's description of the searches.
	Subtitle string `json:"subtitle"`
	// GatewayURL replaces AutoTrader's API endpoint, for tests.
	GatewayURL string `json:"gatewayURL"`
	// DealersOnly leaves out private sellers' adverts.
	DealersOnly bool `json:"dealersOnly"`
}

// Monitor is the AutoTrader monitor.
type Monitor struct {
	searches    []*search
	gateway     string
	dealersOnly bool
	subtitleSet string
}

// New builds the monitor from its JSON config.
func New(raw json.RawMessage) (*Monitor, error) {
	var c Config
	if err := monitor.Decode(raw, &c); err != nil {
		return nil, err
	}
	urls := c.Searches
	if c.SearchURL != "" {
		urls = append([]string{c.SearchURL}, urls...)
	}
	if len(urls) == 0 {
		return nil, fmt.Errorf("autotrader needs a searchURL or searches")
	}
	m := &Monitor{gateway: c.GatewayURL, dealersOnly: c.DealersOnly, subtitleSet: c.Subtitle}
	for _, u := range urls {
		s, err := parseSearch(u)
		if err != nil {
			return nil, err
		}
		if c.Postcode != "" && s.query.Get("postcode") == "" {
			s.query.Set("postcode", c.Postcode)
			s.filters = append(s.filters, filter{Filter: "postcode", Selected: []string{c.Postcode}})
		}
		// Asked of AutoTrader too, so a page of results is all dealers.
		if c.DealersOnly && s.query.Get("seller-type") == "" {
			s.filters = append(s.filters, filter{Filter: "seller_type", Selected: []string{"trade"}})
		}
		m.searches = append(m.searches, s)
	}
	if m.gateway == "" {
		m.gateway = gatewayURL
	}
	return m, nil
}

func (m *Monitor) Poll(ctx context.Context, env monitor.Env) (monitor.Result, error) {
	listings, err := m.fetchAll(ctx, env.HTTP)
	if err != nil {
		// If AutoTrader starts blocking us, the next poll just tries again.
		return monitor.Result{}, err
	}
	if m.dealersOnly {
		listings = dealers(listings)
	}
	var baselinedFor string
	if _, err := env.State.Get(baselineKey, &baselinedFor); err != nil {
		return monitor.Result{}, err
	}
	baselined := baselinedFor == m.signature()

	// When each advert first turned up. Without a record yet (the first
	// check, or the first since this was added), the adverts there are
	// of unknown age, so they don't count as recent.
	now := env.Now()
	seen := map[string]sighting{}
	recorded, err := env.State.Get(seenKey, &seen)
	if err != nil {
		return monitor.Result{}, err
	}
	fresh := false
	for _, l := range listings {
		s, ok := seen[l.AdvertID]
		if !ok && recorded && baselined {
			s.First = now
		}
		s.Last = now
		seen[l.AdvertID] = s
		if !s.First.IsZero() && now.Sub(s.First) < recent {
			fresh = true
		}
	}
	for id, s := range seen {
		if now.Sub(s.Last) > forget {
			delete(seen, id)
		}
	}
	if err := env.State.Set(seenKey, seen); err != nil {
		return monitor.Result{}, err
	}

	res := monitor.Result{Blocks: []monitor.Block{m.list(listings)}, Summary: summary(listings), Subtitle: m.subtitle(), Timely: true,
		// Nothing new this week: off the dashboard until there is.
		Background: !fresh}
	for _, l := range listings {
		res.Events = append(res.Events, monitor.Event{
			Key:      "advert:" + l.AdvertID,
			Title:    strings.TrimSpace(fmt.Sprintf("New %s · %s", l.Title, l.Price)),
			Body:     l.summary(),
			URL:      l.url(),
			Image:    l.image(),
			Priority: monitor.PriorityHigh,
			Quiet:    !baselined,
		})
	}
	if !baselined {
		env.Log.Info("watching searches", "searches", len(m.searches), "listed", len(listings))
		if err := env.State.Set(baselineKey, m.signature()); err != nil {
			return monitor.Result{}, err
		}
	}
	return res, nil
}

type listing struct {
	Type             string   `json:"type"`
	AdvertID         string   `json:"advertId"`
	Title            string   `json:"title"`
	SubTitle         string   `json:"subTitle"`
	AttentionGrabber string   `json:"attentionGrabber"`
	Price            string   `json:"price"`
	VehicleLocation  string   `json:"vehicleLocation"`
	SellerType       string   `json:"sellerType"`
	Images           []string `json:"images"`
	Badges           []struct {
		Type        string `json:"type"`
		DisplayText string `json:"displayText"`
	} `json:"badges"`
}

type graphQLResponse struct {
	Data struct {
		SearchResults struct {
			Listings []listing `json:"listings"`
		} `json:"searchResults"`
	} `json:"data"`
	Errors []struct {
		Message string `json:"message"`
	} `json:"errors"`
}

// fetchAll returns the first page of each search's results together, each
// advert once, newest first. Advert IDs start with the date and grow with
// time, so a longer or larger ID is newer.
func (m *Monitor) fetchAll(ctx context.Context, client *http.Client) ([]listing, error) {
	var all []listing
	got := map[string]bool{}
	for _, s := range m.searches {
		listings, err := m.fetch(ctx, client, s)
		if err != nil {
			if len(m.searches) > 1 {
				err = fmt.Errorf("%s: %w", s.describe(), err)
			}
			return nil, err
		}
		for _, l := range listings {
			if !got[l.AdvertID] {
				got[l.AdvertID] = true
				all = append(all, l)
			}
		}
	}
	sort.SliceStable(all, func(i, j int) bool { return newer(all[i].AdvertID, all[j].AdvertID) })
	return all, nil
}

// signature names the set of searches: their API filters, in order.
func (m *Monitor) signature() string {
	var b strings.Builder
	for _, s := range m.searches {
		f, _ := json.Marshal(s.filters)
		b.WriteString(s.channel)
		b.Write(f)
		b.WriteByte('\n')
	}
	return b.String()
}

// newer reports whether advert ID a is newer than b.
func newer(a, b string) bool {
	if len(a) != len(b) {
		return len(a) > len(b)
	}
	return a > b
}

// fetch returns the first page of a search's results, newest first. Only
// genuine results count: promoted adverts and suggestions don't necessarily
// match the search.
func (m *Monitor) fetch(ctx context.Context, client *http.Client, s *search) ([]listing, error) {
	body, err := json.Marshal([]map[string]any{{
		"operationName": "SearchResultsListingsGridQuery",
		"query":         listingsQuery,
		"variables": map[string]any{
			"filters":      s.filters,
			"channel":      s.channel,
			"page":         1,
			"sortBy":       "most_recent",
			"listingType":  nil,
			"searchId":     newSearchID(),
			"featureFlags": []string{},
		},
	}})
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.gateway, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Origin", siteURL)
	req.Header.Set("Referer", siteURL+"/car-search")
	req.Header.Set("x-sauron-app-name", "sauron-search-results-app")

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("search returned %s", resp.Status)
	}

	var results []graphQLResponse
	if err := json.NewDecoder(resp.Body).Decode(&results); err != nil {
		return nil, fmt.Errorf("decoding search results: %w", err)
	}
	if len(results) == 0 {
		return nil, fmt.Errorf("empty search response")
	}
	if len(results[0].Errors) > 0 {
		return nil, fmt.Errorf("search failed: %s", results[0].Errors[0].Message)
	}

	var listings []listing
	for _, l := range results[0].Data.SearchResults.Listings {
		if l.Type == "NATURAL_LISTING" && l.AdvertID != "" {
			listings = append(listings, l)
		}
	}
	return listings, nil
}

// subtitle describes the searches, and says when private sellers are left
// out.
func (m *Monitor) subtitle() string {
	d := m.subtitleSet
	if d == "" {
		var parts []string
		for _, s := range m.searches {
			parts = append(parts, s.describe())
		}
		d = strings.Join(parts, " | ")
	}
	if m.dealersOnly {
		return d + " · dealers"
	}
	return d
}

// dealers keeps only trade sellers' adverts.
func dealers(listings []listing) []listing {
	var out []listing
	for _, l := range listings {
		if l.SellerType == "TRADE" {
			out = append(out, l)
		}
	}
	return out
}

func (m *Monitor) list(listings []listing) monitor.Block {
	b := monitor.Block{
		Type:  monitor.BlockList,
		Title: fmt.Sprintf("%d listed", len(listings)),
		Items: []monitor.Item{},
	}
	for _, l := range listings {
		it := monitor.Item{
			Title:    strings.TrimSpace(l.Title + " · " + l.Price),
			Subtitle: l.summary(),
			Detail:   l.SubTitle,
			URL:      l.url(),
			Image:    l.image(),
		}
		if l.writeOff() != "" {
			it.Tone = monitor.ToneWarn
		}
		b.Items = append(b.Items, it)
	}
	return b
}

// summary is how many are listed, the newest and the cheapest.
func summary(listings []listing) []monitor.Stat {
	out := []monitor.Stat{{Label: "Listed", Value: strconv.Itoa(len(listings))}}
	if len(listings) == 0 {
		return out
	}
	newest := listings[0]
	out = append(out, monitor.Stat{Label: "Newest", Value: newest.Price, Detail: newest.brief()})
	cheapest, best := -1, 0
	for i, l := range listings {
		if p, ok := price(l.Price); ok && (cheapest < 0 || p < best) {
			cheapest, best = i, p
		}
	}
	if cheapest > 0 {
		l := listings[cheapest]
		out = append(out, monitor.Stat{Label: "Cheapest", Value: l.Price, Detail: l.brief()})
	}
	return out
}

// brief is the year and mileage, e.g. "2022 (22 reg) · 14,000 miles".
func (l *listing) brief() string {
	var parts []string
	for _, b := range l.Badges {
		switch b.Type {
		case "REGISTERED_YEAR", "MILEAGE":
			parts = append(parts, b.DisplayText)
		}
	}
	return strings.Join(parts, " · ")
}

// price reads a price such as "£13,871" in whole pounds.
func price(s string) (int, bool) {
	digits := strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, strings.SplitN(s, ".", 2)[0])
	n, err := strconv.Atoi(digits)
	return n, err == nil
}

func (l *listing) url() string { return siteURL + "/car-details/" + l.AdvertID }

func (l *listing) image() string {
	if len(l.Images) == 0 {
		return ""
	}
	return strings.Replace(l.Images[0], "{resize}", "w800h600", 1)
}

// summary is a one-line description: year, mileage, location, seller and
// anything worth a warning.
func (l *listing) summary() string {
	var parts []string
	add := func(s string) {
		if s != "" {
			parts = append(parts, s)
		}
	}
	add(l.brief())
	add(l.VehicleLocation)
	add(sellerName(l.SellerType))
	if w := l.writeOff(); w != "" {
		add(w)
	}
	return strings.Join(parts, " · ")
}

func (l *listing) writeOff() string {
	for _, b := range l.Badges {
		if b.Type == "WRITE_OFF_CATEGORY" {
			return b.DisplayText + " write-off"
		}
	}
	return ""
}

func sellerName(t string) string {
	switch t {
	case "PRIVATE":
		return "Private"
	case "TRADE":
		return "Dealer"
	default:
		return ""
	}
}

// newSearchID makes a random UUID, as the site sends with each search.
func newSearchID() string {
	b := make([]byte, 16)
	rand.Read(b)
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}
