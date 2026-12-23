package support

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// History reads a Prometheus server.
type History struct {
	// Such as http://prometheus:9090.
	URL    string
	Client *http.Client
}

// Names returns the names of everything that was measured.
func (h History) Names(ctx context.Context) ([]string, error) {
	var names []string
	err := h.get(ctx, "/api/v1/label/__name__/values", nil, &names)
	return names, err
}

// Write puts every sample of one name into the OpenMetrics format, from which "promtool tsdb create-blocks-from" makes
// a database again.
func (h History) Write(ctx context.Context, w io.Writer, name string, until time.Time, period time.Duration) error {
	var found struct {
		Result []struct {
			Metric map[string]string `json:"metric"`
			Values [][2]any          `json:"values"`
		} `json:"result"`
	}
	query := url.Values{
		"query": {fmt.Sprintf("{__name__=%q}[%ds]", name, int(period.Seconds()))}, "time": {strconv.FormatInt(until.Unix(), 10)},
	}
	if err := h.get(ctx, "/api/v1/query", query, &found); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	out := bufio.NewWriter(w)
	for _, series := range found.Result {
		labels := labelsOf(series.Metric)
		for _, sample := range series.Values {
			at, isNumber := sample[0].(float64)
			value, isText := sample[1].(string)
			if !isNumber || !isText {
				return fmt.Errorf("%s: a sample is not a pair of a time and a value", name)
			}
			fmt.Fprintf(out, "%s%s %s %s\n", name, labels, value, strconv.FormatFloat(at, 'f', 3, 64))
		}
	}
	return out.Flush()
}

func labelsOf(metric map[string]string) string {
	var labels []string
	for _, name := range slices.Sorted(maps.Keys(metric)) {
		if name != "__name__" {
			labels = append(labels, fmt.Sprintf("%s=\"%s\"", name, escape.Replace(metric[name])))
		}
	}
	if len(labels) == 0 {
		return ""
	}
	return "{" + strings.Join(labels, ",") + "}"
}

var escape = strings.NewReplacer(`\`, `\\`, "\n", `\n`, `"`, `\"`)

// Alert is one that Prometheus has raised.
type Alert struct {
	Labels      map[string]string `json:"labels"`
	Annotations map[string]string `json:"annotations"`
	State       string            `json:"state"`
	ActiveAt    time.Time         `json:"activeAt"`
}

// Firing returns the alerts that somebody has to do something about, the oldest first.
func (h History) Firing(ctx context.Context) ([]Alert, error) {
	var found struct {
		Alerts []Alert `json:"alerts"`
	}
	if err := h.get(ctx, "/api/v1/alerts", nil, &found); err != nil {
		return nil, err
	}
	firing := slices.DeleteFunc(found.Alerts, func(a Alert) bool { return a.State != "firing" })
	slices.SortStableFunc(firing, func(a, b Alert) int { return a.ActiveAt.Compare(b.ActiveAt) })
	return firing, nil
}

func (h History) get(ctx context.Context, path string, query url.Values, into any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(h.URL, "/")+path+"?"+query.Encode(), nil)
	if err != nil {
		return err
	}
	resp, err := h.Client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var answer struct {
		Status string          `json:"status"`
		Error  string          `json:"error"`
		Data   json.RawMessage `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&answer); err != nil {
		return fmt.Errorf("prometheus answers %s: %w", resp.Status, err)
	}
	if answer.Status != "success" {
		return errors.New("prometheus: " + answer.Error)
	}
	return json.Unmarshal(answer.Data, into)
}
