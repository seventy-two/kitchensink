package away

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// client reads Home Assistant's REST API.
type client struct {
	http        *http.Client
	base, token string
}

// entity is one entity's state and when it changed to it. History leaves
// the ID out of all but the first of each entity's states.
type entity struct {
	ID      string    `json:"entity_id"`
	State   string    `json:"state"`
	Changed time.Time `json:"last_changed"`
}

func (c *client) get(ctx context.Context, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	resp, err := c.http.Do(req)
	if err != nil {
		// url.Error repeats the whole URL; the inner error says enough.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return fmt.Errorf("Home Assistant unreachable: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("Home Assistant: %s", resp.Status)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(out); err != nil {
		return fmt.Errorf("Home Assistant: decoding its answer: %w", err)
	}
	return nil
}

// states returns every entity, by ID.
func (c *client) states(ctx context.Context) (map[string]entity, error) {
	var list []entity
	if err := c.get(ctx, "/api/states", &list); err != nil {
		return nil, err
	}
	out := make(map[string]entity, len(list))
	for _, e := range list {
		out[e.ID] = e
	}
	return out, nil
}

// history returns the states the entities have been in since from, oldest
// first, by ID.
func (c *client) history(ctx context.Context, ids []string, from time.Time) (map[string][]entity, error) {
	q := url.Values{
		"filter_entity_id":         {strings.Join(ids, ",")},
		"minimal_response":         {""},
		"significant_changes_only": {"0"},
		// Without an end it stops a day after from.
		"end_time": {time.Now().Add(time.Hour).UTC().Format(time.RFC3339)},
	}
	var lists [][]entity
	if err := c.get(ctx, "/api/history/period/"+from.UTC().Format(time.RFC3339)+"?"+q.Encode(), &lists); err != nil {
		return nil, err
	}
	out := map[string][]entity{}
	for _, l := range lists {
		if len(l) > 0 {
			out[l[0].ID] = l
		}
	}
	return out, nil
}
