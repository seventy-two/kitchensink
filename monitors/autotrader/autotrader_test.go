package autotrader

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/seventy-two/kitchensink/monitor"
	"github.com/seventy-two/kitchensink/monitor/monitortest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testSearchURL = "https://www.autotrader.co.uk/car-search?channel=cars&flrfc=1&make=Mazda&maxPrice=14000&model=Mazda3&postcode=SW1A%201AA&sort=relevance&transmission=Automatic&year-from=2021"

var now = time.Date(2026, 10, 10, 12, 0, 0, 0, time.UTC)

func TestParseSearch(t *testing.T) {
	s, err := parseSearch(testSearchURL)
	require.NoError(t, err)
	assert.Equal(t, "cars", s.channel)
	assert.Equal(t, "Mazda3", s.name())
	assert.Equal(t, []filter{
		{Filter: "price_search_type", Selected: []string{"total"}},
		{Filter: "make", Selected: []string{"Mazda"}},
		{Filter: "max_price", Selected: []string{"14000"}},
		{Filter: "model", Selected: []string{"Mazda3"}},
		{Filter: "postcode", Selected: []string{"SW1A 1AA"}},
		{Filter: "transmission", Selected: []string{"Automatic"}},
		{Filter: "min_year_manufactured", Selected: []string{"2021"}},
	}, s.filters)

	s, err = parseSearch("https://www.autotrader.co.uk/car-search?keywords=auto+hold&maximum-mileage=50000&year-from=2022&body-type=Hatchback&body-type=Estate")
	require.NoError(t, err, "no make searches every make")
	assert.Equal(t, []filter{
		{Filter: "price_search_type", Selected: []string{"total"}},
		{Filter: "body_type", Selected: []string{"Hatchback", "Estate"}},
		{Filter: "keywords", Selected: []string{"auto hold"}},
		{Filter: "max_mileage", Selected: []string{"50000"}},
		{Filter: "min_year_manufactured", Selected: []string{"2022"}},
	}, s.filters)
}

func listingJSON(id, typ string) string {
	return `{"type":"` + typ + `","advertId":"` + id + `","title":"Mazda Mazda3","subTitle":"2.0 Sport Lux Auto","price":"£13,900","vehicleLocation":"Aldershot (82 miles)","sellerType":"PRIVATE","attentionGrabber":"Full service history","images":["https://m.atcdn.co.uk/a/media/{resize}/abc.jpg"],"badges":[{"type":"MILEAGE","displayText":"36,500 miles"},{"type":"REGISTERED_YEAR","displayText":"2022 (22 reg)"},{"type":"WRITE_OFF_CATEGORY","displayText":"Cat N"},{"type":"PI_GOOD","displayText":"Good price"}]}`
}

func results(listings ...string) []byte {
	return []byte(`[{"data":{"searchResults":{"listings":[` + strings.Join(listings, ",") + `]}}}]`)
}

func newMonitor(t *testing.T, gw string) *Monitor {
	t.Helper()
	raw, _ := json.Marshal(map[string]string{"searchURL": testSearchURL, "gatewayURL": gw})
	m, err := New(raw)
	require.NoError(t, err)
	return m
}

func TestFirstPollIsQuiet(t *testing.T) {
	srv := monitortest.Serve(t, "/dev/null")
	srv.Reply(http.StatusOK, results(listingJSON("1", "NATURAL_LISTING"), listingJSON("ad", "PROMOTED_LISTING")))
	m := newMonitor(t, srv.URL)
	env := monitortest.Env(now)

	res, err := m.Poll(context.Background(), env)
	require.NoError(t, err)
	require.Equal(t, []string{"advert:1"}, monitortest.Keys(res.Events), "promoted adverts are ignored")
	assert.True(t, res.Events[0].Quiet, "already listed on the first check")

	srv.Reply(http.StatusOK, results(listingJSON("2", "NATURAL_LISTING"), listingJSON("1", "NATURAL_LISTING")))
	res, err = m.Poll(context.Background(), env)
	require.NoError(t, err)
	require.Len(t, res.Events, 2, "the engine drops the repeat of advert 1")
	e := res.Events[0]
	assert.False(t, e.Quiet)
	assert.Equal(t, "advert:2", e.Key)
	assert.Equal(t, "New Mazda Mazda3 · £13,900", e.Title)
	assert.Equal(t, "36,500 miles · 2022 (22 reg) · Aldershot (82 miles) · Private · Cat N write-off", e.Body)
	assert.Equal(t, "https://www.autotrader.co.uk/car-details/2", e.URL)
	assert.Equal(t, "https://m.atcdn.co.uk/a/media/w800h600/abc.jpg", e.Image)
	assert.Equal(t, monitor.PriorityHigh, e.Priority)

	var body []map[string]any
	require.NoError(t, json.Unmarshal(srv.Requests()[0].Body, &body))
	vars := body[0]["variables"].(map[string]any)
	assert.Equal(t, "most_recent", vars["sortBy"])
	assert.Len(t, vars["filters"], 7)
	assert.Equal(t, userAgent, srv.Requests()[0].Header.Get("User-Agent"))
}

func TestList(t *testing.T) {
	srv := monitortest.Serve(t, "/dev/null")
	srv.Reply(http.StatusOK, results(listingJSON("1", "NATURAL_LISTING")))
	res, err := newMonitor(t, srv.URL).Poll(context.Background(), monitortest.Env(now))
	require.NoError(t, err)
	require.Len(t, res.Blocks, 1)
	b := res.Blocks[0]
	assert.Equal(t, "1 listed", b.Title)
	require.Len(t, b.Items, 1)
	assert.Equal(t, "Mazda Mazda3 · £13,900", b.Items[0].Title)
	assert.Equal(t, "2.0 Sport Lux Auto", b.Items[0].Detail)
	assert.Equal(t, monitor.ToneWarn, b.Items[0].Tone, "write-offs are flagged")
}

func TestPollErrors(t *testing.T) {
	for name, reply := range map[string]struct {
		status int
		body   string
	}{
		"blocked":       {http.StatusForbidden, "challenge"},
		"graphql error": {http.StatusOK, `[{"errors":[{"message":"Some input filters were invalid"}]}]`},
		"not json":      {http.StatusOK, `<html>Just a moment...</html>`},
	} {
		t.Run(name, func(t *testing.T) {
			srv := monitortest.Serve(t, "/dev/null")
			srv.Reply(reply.status, []byte(reply.body))
			env := monitortest.Env(now)
			_, err := newMonitor(t, srv.URL).Poll(context.Background(), env)
			assert.Error(t, err)
			var baselined string
			ok, _ := env.State.Get(baselineKey, &baselined)
			assert.False(t, ok, "a failed check doesn't count as the baseline")
		})
	}
}

func TestNewSearchID(t *testing.T) {
	id := newSearchID()
	assert.Regexp(t, `^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`, id)
	assert.NotEqual(t, id, newSearchID())
}

func TestSummary(t *testing.T) {
	car := func(price, year string) listing {
		l := listing{Price: price}
		l.Badges = append(l.Badges, struct {
			Type        string `json:"type"`
			DisplayText string `json:"displayText"`
		}{"REGISTERED_YEAR", year})
		return l
	}
	got := summary([]listing{car("£13,871", "2024"), car("£12,000", "2022"), car("£12,700", "2023")})
	assert.Equal(t, []monitor.Stat{
		{Label: "Listed", Value: "3"},
		{Label: "Newest", Value: "£13,871", Detail: "2024"},
		{Label: "Cheapest", Value: "£12,000", Detail: "2022"},
	}, got)

	got = summary([]listing{car("£9,000", "2020")})
	assert.Len(t, got, 2, "no cheapest when it's the newest")
	assert.Equal(t, []monitor.Stat{{Label: "Listed", Value: "0"}}, summary(nil))
}

func TestPrice(t *testing.T) {
	p, ok := price("£13,871")
	assert.True(t, ok)
	assert.Equal(t, 13871, p)
	p, _ = price("£9,999.50")
	assert.Equal(t, 9999, p)
	_, ok = price("POA")
	assert.False(t, ok)
}

func TestDescribe(t *testing.T) {
	for raw, want := range map[string]string{
		testSearchURL: "Mazda3 · Automatic · up to £14,000 · 2021 on",
		"https://www.autotrader.co.uk/car-search?make=Ford&model=Focus&price-from=5000&price-to=12500&year-from=2018&year-to=2020": "Ford Focus · £5,000–£12,500 · 2018–2020",
		"https://www.autotrader.co.uk/car-search?make=Honda&postcode=SW1A%201AA":                                                   "Honda",
		"https://www.autotrader.co.uk/car-search?keywords=auto+hold&maximum-mileage=50000&year-from=2022&postcode=SW1A%201AA":      `2022 on · up to 50,000 miles · "auto hold"`,
	} {
		s, err := parseSearch(raw)
		require.NoError(t, err)
		assert.Equal(t, want, s.describe(), raw)
		assert.NotContains(t, s.describe(), "SW1A", "no postcode")
	}
}

func TestHiddenWithoutANewAdvertThisWeek(t *testing.T) {
	srv := monitortest.Serve(t, "/dev/null")
	srv.Reply(http.StatusOK, results(listingJSON("1", "NATURAL_LISTING")))
	m := newMonitor(t, srv.URL)
	env := monitortest.Env(now)
	poll := func(at time.Time) monitor.Result {
		t.Helper()
		env.Now = func() time.Time { return at }
		res, err := m.Poll(context.Background(), env)
		require.NoError(t, err)
		return res
	}

	assert.True(t, poll(now).Background, "adverts there at the first check are of unknown age")
	srv.Reply(http.StatusOK, results(listingJSON("2", "NATURAL_LISTING"), listingJSON("1", "NATURAL_LISTING")))
	res := poll(now.Add(time.Hour))
	assert.False(t, res.Background, "a new advert")
	assert.Len(t, res.Blocks[0].Items, 2, "the panel lists them all")
	assert.False(t, poll(now.Add(7*24*time.Hour)).Background, "still under a week since it turned up")
	assert.True(t, poll(now.Add(7*24*time.Hour+2*time.Hour)).Background, "a week on")
}

func TestAdvertsBeforeSightingsCountAsOld(t *testing.T) {
	srv := monitortest.Serve(t, "/dev/null")
	srv.Reply(http.StatusOK, results(listingJSON("1", "NATURAL_LISTING")))
	env := monitortest.Env(now)
	m := newMonitor(t, srv.URL)
	require.NoError(t, env.State.Set(baselineKey, m.signature()))
	res, err := m.Poll(context.Background(), env)
	require.NoError(t, err)
	assert.True(t, res.Background, "already there before sightings were kept")
}

func TestDealersOnly(t *testing.T) {
	srv := monitortest.Serve(t, "/dev/null")
	dealer := strings.Replace(listingJSON("2", "NATURAL_LISTING"), `"sellerType":"PRIVATE"`, `"sellerType":"TRADE"`, 1)
	srv.Reply(http.StatusOK, results(listingJSON("1", "NATURAL_LISTING"), dealer))
	raw, _ := json.Marshal(map[string]any{"searchURL": testSearchURL, "gatewayURL": srv.URL, "dealersOnly": true})
	m, err := New(raw)
	require.NoError(t, err)

	res, err := m.Poll(context.Background(), monitortest.Env(now))
	require.NoError(t, err)
	assert.Equal(t, []string{"advert:2"}, monitortest.Keys(res.Events), "the private seller's advert is left out")
	assert.Equal(t, "1 listed", res.Blocks[0].Title)
	assert.Equal(t, "Mazda3 · Automatic · up to £14,000 · 2021 on · dealers", res.Subtitle)

	var body []map[string]any
	require.NoError(t, json.Unmarshal(srv.Requests()[0].Body, &body))
	assert.Contains(t, body[0]["variables"].(map[string]any)["filters"],
		map[string]any{"filter": "seller_type", "selected": []any{"trade"}}, "AutoTrader is asked for dealers too")
}

// TestSearchesMerged checks that several searches' adverts are listed
// together, each once, newest first.
func TestSearchesMerged(t *testing.T) {
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(b))
		if strings.Contains(string(b), `"Mazda3"`) {
			w.Write(results(listingJSON("202612020000005", "NATURAL_LISTING"), listingJSON("202612010000009", "NATURAL_LISTING")))
			return
		}
		w.Write(results(listingJSON("202612020000007", "NATURAL_LISTING"), listingJSON("202612020000005", "NATURAL_LISTING")))
	}))
	t.Cleanup(srv.Close)
	raw, _ := json.Marshal(map[string]any{
		"searches": []string{
			"https://www.autotrader.co.uk/car-search?keywords=auto+hold&maximum-mileage=50000&year-from=2022",
			"https://www.autotrader.co.uk/car-search?make=Mazda&model=Mazda3&year-from=2022",
		},
		"postcode":   "SW1A 1AA",
		"gatewayURL": srv.URL,
	})
	m, err := New(raw)
	require.NoError(t, err)

	res, err := m.Poll(context.Background(), monitortest.Env(now))
	require.NoError(t, err)
	assert.Equal(t, []string{"advert:202612020000007", "advert:202612020000005", "advert:202612010000009"}, monitortest.Keys(res.Events))
	assert.Equal(t, "3 listed", res.Blocks[0].Title)
	assert.Equal(t, `2022 on · up to 50,000 miles · "auto hold" | Mazda3 · 2022 on`, res.Subtitle)
	require.Len(t, bodies, 2)
	for _, b := range bodies {
		assert.Contains(t, b, `{"filter":"postcode","selected":["SW1A 1AA"]}`, "the postcode goes in every search")
	}

	raw, _ = json.Marshal(map[string]any{"searches": []string{"https://www.autotrader.co.uk/car-search?make=Mazda"}, "subtitle": "Auto hold", "dealersOnly": true})
	m, err = New(raw)
	require.NoError(t, err)
	assert.Equal(t, "Auto hold · dealers", m.subtitle())

	_, err = New([]byte(`{}`))
	assert.Error(t, err, "a search is needed")
}

func TestNewer(t *testing.T) {
	assert.True(t, newer("202612020000007", "202612020000005"))
	assert.True(t, newer("2026120200000010", "202612020000009"), "a longer ID is newer")
	assert.False(t, newer("202612010000009", "202612020000005"))
}

func TestChangedSearchesStartQuiet(t *testing.T) {
	srv := monitortest.Serve(t, "/dev/null")
	srv.Reply(http.StatusOK, results(listingJSON("1", "NATURAL_LISTING")))
	env := monitortest.Env(now)
	res, err := newMonitor(t, srv.URL).Poll(context.Background(), env)
	require.NoError(t, err)
	assert.True(t, res.Events[0].Quiet)

	srv.Reply(http.StatusOK, results(listingJSON("2", "NATURAL_LISTING"), listingJSON("1", "NATURAL_LISTING")))
	raw, _ := json.Marshal(map[string]any{"searches": []string{"https://www.autotrader.co.uk/car-search?keywords=auto+hold"}, "gatewayURL": srv.URL})
	m, err := New(raw)
	require.NoError(t, err)
	res, err = m.Poll(context.Background(), env)
	require.NoError(t, err)
	require.Len(t, res.Events, 2)
	assert.True(t, res.Events[0].Quiet, "a new search's first adverts aren't news")
	assert.True(t, res.Background, "nor do they count as recent")

	srv.Reply(http.StatusOK, results(listingJSON("3", "NATURAL_LISTING")))
	res, err = m.Poll(context.Background(), env)
	require.NoError(t, err)
	assert.False(t, res.Events[0].Quiet, "after that, new adverts notify")
}
