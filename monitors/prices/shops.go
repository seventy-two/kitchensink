package prices

import (
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"math"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// offer is one listing of something at a shop.
type offer struct {
	Shop  string `json:"shop"`
	Title string `json:"title"`
	URL   string `json:"url"`
	// Pence is the price including VAT, and postage where the shop says it
	// (eBay).
	Pence   int  `json:"pence"`
	Used    bool `json:"used,omitempty"`
	InStock bool `json:"inStock"`
}

// errBlocked is a page that isn't the shop's listing but a check that a
// person's asking. It's never worked round: the shop is tried again at the
// next check.
var errBlocked = errors.New("the shop asked for a browser check")

// parsers read a shop's search or category page, by Source.Kind.
var parsers = map[string]func(page string, base *url.URL) ([]offer, error){
	"jsonld":  parseJSONLD,
	"magento": parseMagento,
	"amazon":  parseAmazon,
}

var ldScript = regexp.MustCompile(`(?s)<script[^>]*application/ld\+json[^>]*>(.*?)</script>`)

// ldProduct is schema.org's Product, as far as it's needed.
type ldProduct struct {
	Type   string `json:"@type"`
	Name   string `json:"name"`
	URL    string `json:"url"`
	Offers struct {
		Price        json.RawMessage `json:"price"` // a number or a string
		Availability string          `json:"availability"`
		URL          string          `json:"url"`
	} `json:"offers"`
}

// parseJSONLD reads the schema.org ItemList a category page carries for
// search engines (Overclockers UK).
func parseJSONLD(page string, base *url.URL) ([]offer, error) {
	var out []offer
	found := false
	for _, m := range ldScript.FindAllStringSubmatch(page, -1) {
		var list struct {
			Type  string `json:"@type"`
			Items []struct {
				Item ldProduct `json:"item"`
			} `json:"itemListElement"`
		}
		// Other scripts have other shapes; only the list is wanted.
		if json.Unmarshal([]byte(m[1]), &list) != nil || list.Type != "ItemList" {
			continue
		}
		found = true
		for _, it := range list.Items {
			p := it.Item
			pence, ok := parsePence(strings.Trim(string(p.Offers.Price), `"`))
			if !ok {
				continue
			}
			link := p.URL
			if link == "" {
				link = p.Offers.URL
			}
			out = append(out, offer{
				Title: clean(p.Name), URL: resolve(base, link), Pence: pence,
				InStock: strings.HasSuffix(p.Offers.Availability, "/InStock"),
			})
		}
	}
	if !found {
		return nil, errors.New("no product list on the page")
	}
	return out, nil
}

var (
	magentoLink  = regexp.MustCompile(`(?s)class="product-item-link"\s+href="([^"]+)"[^>]*>(.*?)</a>`)
	magentoPrice = regexp.MustCompile(`data-label="Incl[^"]*"\s+data-price-amount="([\d.]+)"`)
)

// parseMagento reads a Magento shop's search results (AWD-IT). Only the
// results grid counts: its menus list other products too.
func parseMagento(page string, base *url.URL) ([]offer, error) {
	parts := strings.Split(page, `<li class="item product product-item">`)
	if len(parts) == 1 {
		if strings.Contains(page, "catalogsearch") {
			return nil, nil // a search that found nothing
		}
		return nil, errors.New("no search results on the page")
	}
	var out []offer
	for _, part := range parts[1:] {
		link, price := magentoLink.FindStringSubmatch(part), magentoPrice.FindStringSubmatch(part)
		if link == nil || price == nil {
			continue
		}
		pence, ok := parsePence(price[1])
		if !ok {
			continue
		}
		out = append(out, offer{
			Title: clean(link[2]), URL: resolve(base, html.UnescapeString(link[1])), Pence: pence,
			InStock: strings.Contains(part, `class="stock-status available"`),
		})
	}
	if len(out) == 0 {
		return nil, errors.New("search results have changed shape")
	}
	return out, nil
}

var (
	amazonTitle = regexp.MustCompile(`<h2[^>]*aria-label="([^"]+)"`)
	amazonASIN  = regexp.MustCompile(`(?:/|%2F)dp(?:/|%2F)([A-Z0-9]{10})`)
	amazonPrice = regexp.MustCompile(`<span class="a-price"[^>]*><span class="a-offscreen">£([\d,]+\.\d\d)</span>`)
)

// parseAmazon reads Amazon's search results. A result with a price can be
// bought, but perhaps from a marketplace seller: the page doesn't say.
func parseAmazon(page string, base *url.URL) ([]offer, error) {
	parts := strings.Split(page, `data-component-type="s-search-result"`)
	if len(parts) == 1 {
		if strings.Contains(page, "bm-verify") || strings.Contains(page, "validateCaptcha") {
			return nil, errBlocked
		}
		return nil, errors.New("no search results on the page")
	}
	var out []offer
	for _, part := range parts[1:] {
		title, asin := amazonTitle.FindStringSubmatch(part), amazonASIN.FindStringSubmatch(part)
		price := amazonPrice.FindStringSubmatch(part)
		if title == nil || asin == nil || price == nil {
			continue
		}
		if pence, ok := parsePence(price[1]); ok {
			name := strings.TrimPrefix(clean(title[1]), "Sponsored Ad - ")
			out = append(out, offer{Title: name, URL: resolve(base, "/dp/"+asin[1]), Pence: pence, InStock: true})
		}
	}
	if len(out) == 0 {
		return nil, errors.New("search results have changed shape")
	}
	return out, nil
}

var tags = regexp.MustCompile(`<[^>]*>`)

func clean(s string) string {
	return strings.Join(strings.Fields(html.UnescapeString(tags.ReplaceAllString(s, " "))), " ")
}

func resolve(base *url.URL, ref string) string {
	u, err := base.Parse(ref)
	if err != nil {
		return ref
	}
	return u.String()
}

// parsePence reads "1,234.56" or "£420" as pence.
func parsePence(s string) (int, bool) {
	s = strings.ReplaceAll(strings.TrimPrefix(strings.TrimSpace(s), "£"), ",", "")
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || !(v > 0 && v < 1e6) {
		return 0, false
	}
	return int(math.Round(v * 100)), true
}

// pounds writes pence as "£419.99", or "£420" when it's whole.
func pounds(p int) string {
	if p%100 == 0 {
		return fmt.Sprintf("£%d", p/100)
	}
	return fmt.Sprintf("£%d.%02d", p/100, p%100)
}
