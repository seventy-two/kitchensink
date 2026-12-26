package prices

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// EBay is a Production keyset for eBay's Browse API, as the ebay monitor's.
type EBay struct {
	ClientID     string `json:"clientId"`
	ClientSecret string `json:"clientSecret"`
	// MinFeedback and MinSales are the least a seller's positive feedback
	// (percent, default 98) and feedback score (default 100) can be, since
	// dear parts attract scams.
	MinFeedback float64 `json:"minFeedback"`
	MinSales    int     `json:"minSales"`
	// APIURL replaces https://api.ebay.com, for tests.
	APIURL string `json:"apiURL"`
}

type ebay struct {
	cfg     EBay
	mu      sync.Mutex
	token   string
	expires time.Time
}

type amount struct {
	Value    string `json:"value"`
	Currency string `json:"currency"`
}

func (a amount) pence() (int, bool) {
	if a.Currency != "GBP" {
		return 0, false
	}
	if v, err := strconv.ParseFloat(a.Value, 64); err == nil && v == 0 {
		return 0, true // free postage
	}
	return parsePence(a.Value)
}

// search is the cheapest Buy It Now listings in the UK from established
// sellers, new or used, postage included.
func (e *ebay) search(ctx context.Context, client *http.Client, now time.Time, query string, used bool, minPence, maxPence int) ([]offer, error) {
	token, err := e.signIn(ctx, client, now)
	if err != nil {
		return nil, fmt.Errorf("eBay sign-in: %w", err)
	}
	conditions, shop := "1000", "eBay"
	if used {
		// Refurbished grades and used; not "for parts" (7000).
		conditions, shop = "2000|2010|2020|2030|2500|3000|4000|5000", "eBay used"
	}
	filter := fmt.Sprintf("buyingOptions:{FIXED_PRICE},itemLocationCountry:GB,conditionIds:{%s}", conditions)
	if maxPence > 0 {
		filter += fmt.Sprintf(",price:[%d..%d],priceCurrency:GBP", minPence/100, maxPence/100)
	}
	q := url.Values{"q": {query}, "sort": {"price"}, "limit": {"100"}, "filter": {filter}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, e.cfg.APIURL+"/buy/browse/v1/item_summary/search?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-EBAY-C-MARKETPLACE-ID", "EBAY_GB")
	var body struct {
		Items []struct {
			Title  string `json:"title"`
			URL    string `json:"itemWebUrl"`
			Price  amount `json:"price"`
			Seller struct {
				Name    string `json:"username"`
				Percent string `json:"feedbackPercentage"`
				Score   int    `json:"feedbackScore"`
			} `json:"seller"`
			Shipping []struct {
				Cost *amount `json:"shippingCost"`
			} `json:"shippingOptions"`
		} `json:"itemSummaries"`
	}
	if err := getJSON(client, req, &body); err != nil {
		return nil, fmt.Errorf("eBay search: %w", err)
	}
	var out []offer
	for _, it := range body.Items {
		pence, ok := it.Price.pence()
		percent, _ := strconv.ParseFloat(it.Seller.Percent, 64)
		if !ok || percent < e.cfg.MinFeedback || it.Seller.Score < e.cfg.MinSales {
			continue
		}
		post := -1
		for _, s := range it.Shipping {
			if s.Cost == nil {
				continue
			}
			if p, ok := s.Cost.pence(); ok && (post < 0 || p < post) {
				post = p
			}
		}
		link, _, _ := strings.Cut(it.URL, "?") // the rest is tracking
		out = append(out, offer{Shop: strings.TrimSuffix(shop+": "+it.Seller.Name, ": "), Title: clean(it.Title), URL: link, Pence: pence + max(post, 0), Used: used, InStock: true})
	}
	return out, nil
}

// signIn returns an application token, asking for one when the last has
// expired (they last two hours).
func (e *ebay) signIn(ctx context.Context, client *http.Client, now time.Time) (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.token != "" && now.Before(e.expires) {
		return e.token, nil
	}
	form := url.Values{"grant_type": {"client_credentials"}, "scope": {"https://api.ebay.com/oauth/api_scope"}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.cfg.APIURL+"/identity/v1/oauth2/token", strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.SetBasicAuth(e.cfg.ClientID, e.cfg.ClientSecret)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	var out struct {
		Token   string `json:"access_token"`
		Expires int    `json:"expires_in"`
	}
	if err := getJSON(client, req, &out); err != nil {
		return "", err
	}
	e.token, e.expires = out.Token, now.Add(time.Duration(out.Expires)*time.Second-time.Minute)
	return e.token, nil
}

func getJSON(client *http.Client, req *http.Request, v any) error {
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		return fmt.Errorf("%s: %s", resp.Status, strings.TrimSpace(string(msg)))
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(v)
}
