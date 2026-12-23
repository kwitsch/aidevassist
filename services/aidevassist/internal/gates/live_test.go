package gates

import (
	"context"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/d1"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/config"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/delegate"
)

// ipAddress matches the addresses that network errors quote after a name was resolved.
var ipAddress = regexp.MustCompile(`\[[0-9a-fA-F:.]+(?:%\w+)?\]:\d+|\b\d{1,3}(?:\.\d{1,3}){3}\b(?::\d+)?`)

// redact removes the endpoint from a text that goes to a log.
func redact(endpoint, text string) string {
	text = strings.ReplaceAll(text, endpoint, "<endpoint>")

	if u, err := url.Parse(endpoint); err == nil && u.Host != "" {
		text = strings.ReplaceAll(text, u.Host, "<endpoint>")
		text = strings.ReplaceAll(text, u.Hostname(), "<endpoint>")
	}

	return ipAddress.ReplaceAllString(text, "<address>")
}

func TestRedactHidesTheEndpoint(t *testing.T) {
	const endpoint = "http://decide.test:8080/v1"

	for _, text := range []string{
		`Post "http://decide.test:8080/v1/systemone": EOF`,
		`Post "http://decide.test:8080/other": EOF`,
		"dial tcp decide.test:8080: connection refused",
		"lookup decide.test on 192.0.2.1:53: no such host",
		"dial tcp 192.0.2.7:8080: connection refused",
		"dial tcp [2001:db8::1]:8080: connection refused",
	} {
		got := redact(endpoint, text)

		for _, secret := range []string{"decide.test", "8080", "192.0.2", "2001:db8"} {
			if strings.Contains(got, secret) {
				t.Errorf("redact(%q) = %q, it still holds %q", text, got, secret)
			}
		}
	}
}

// absoluteEndpoint reports whether the address is an http or https URL with a host. redact can
// only find the host of such an address, and without a scheme the client quotes the host alone.
func absoluteEndpoint(endpoint string) bool {
	u, err := url.Parse(endpoint)

	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Hostname() != ""
}

func TestAbsoluteEndpoint(t *testing.T) {
	for endpoint, want := range map[string]bool{
		"http://decide.test:8080/v1": true,
		"https://decide.test":        true,
		"decide.test:8080":           false,
		"decide.test":                false,
		"//decide.test:8080":         false,
		"192.0.2.7:8080":             false,
		"ftp://decide.test":          false,
		"http://:8080":               false,
		"http:decide.test":           false,
		"http://decide.test:port/v1": false,
	} {
		if got := absoluteEndpoint(endpoint); got != want {
			t.Errorf("absoluteEndpoint(%q) = %v, want %v", endpoint, got, want)
		}
	}
}

// TestLiveCatalog asks every fixture of policy/fixtures at the decision model named by
// AIDEVASSIST_LIVE_DECIDE_URL. Run it with -count=1: the test cache knows neither the fixtures nor
// the endpoint.
func TestLiveCatalog(t *testing.T) {
	endpoint := os.Getenv("AIDEVASSIST_LIVE_DECIDE_URL")
	if endpoint == "" {
		t.Skip("AIDEVASSIST_LIVE_DECIDE_URL is not set")
	}

	// The message holds neither the value nor the parse error, which quotes it.
	if !absoluteEndpoint(endpoint) {
		t.Fatal("AIDEVASSIST_LIVE_DECIDE_URL is not an http or https URL with a host")
	}

	key, _ := config.Lookup("decide.model")
	model, _ := key.Default.(string)
	client := &d1.Client{URL: endpoint, Model: model, Timeout: 60 * time.Second}

	for _, e := range All() {
		for _, c := range readFixtures(t, e.Name) {
			t.Run(e.Name+"/"+c.Name, func(t *testing.T) {
				begin := time.Now()
				ok, err := liveCase(t, client, e, c)

				t.Logf("took %v", time.Since(begin).Round(10*time.Millisecond))

				if err != nil {
					t.Fatal(redact(endpoint, err.Error()))
				}

				if !ok {
					t.Error("the answer is on the wrong side")
				}
			})
		}
	}
}

// liveCase asks one case, logs the answer and reports whether it is the wanted one.
func liveCase(t *testing.T, d delegate.Decider, e Entry, c fixture) (bool, error) {
	t.Helper()

	ctx := context.Background()

	switch e.Tool {
	case toolGate:
		out, err := Gate(ctx, d, delegate.Thresholds{Accept: defaultOf("gates.accept"), Reject: defaultOf("gates.reject")}, api.GateInput{Catalog: e.Name, Text: c.Text})
		if err != nil {
			return false, err
		}

		t.Logf("p %.2f: %s, want %s", out.P, out.Verdict, c.Want)

		return out.Verdict == c.Want, nil
	case toolJudge:
		out, err := Judge(ctx, d, api.JudgeInput{Catalog: e.Name, Text: c.Text})
		if err != nil {
			return false, err
		}

		middle := float64(len(e.Rubric)-1) / 2

		t.Logf("score %.2f, want %s of %.1f", out.Score, c.Want, middle)

		if c.Want == "high" {
			return out.Score > middle, nil
		}

		return out.Score < middle, nil
	default:
		out, err := Rank(ctx, d, api.RankInput{Catalog: e.Name, Context: c.Context, Items: c.Items})
		if err != nil {
			return false, err
		}

		t.Logf("order %+v, want %v first", out.Items, c.Best)

		if len(out.Items) < len(c.Best) {
			return false, nil
		}

		for _, item := range out.Items[:len(c.Best)] {
			if !slices.Contains(c.Best, item.Index) {
				return false, nil
			}
		}

		return true, nil
	}
}
