package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/config"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/dataclass"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/projcfg"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/trust"
)

func TestClassify(t *testing.T) {
	cases := map[string]struct {
		err    error
		status int
		code   string
	}{
		"bad request":      {badRequest("task is required"), http.StatusBadRequest, api.CodeBadRequest},
		"scope":            {outOfScope("root /x is outside"), http.StatusForbidden, api.CodeScope},
		"upstream":         {&requestError{status: http.StatusBadGateway, code: api.CodeUpstream, message: "planning failed"}, http.StatusBadGateway, api.CodeUpstream},
		"project file":     {&projcfg.Error{}, http.StatusUnprocessableEntity, api.CodeConfig},
		"no repository":    {fmt.Errorf("%w: /tmp/x", projcfg.ErrNotRepo), http.StatusBadRequest, api.CodeBadRequest},
		"anything else":    {errors.New("git failed"), http.StatusInternalServerError, api.CodeInternal},
		"a canceled call":  {context.Canceled, http.StatusInternalServerError, api.CodeInternal},
		"wrapped request":  {fmt.Errorf("explore: %w", outOfScope("nested")), http.StatusForbidden, api.CodeScope},
		"wrapped file err": {fmt.Errorf("explore: %w", &projcfg.Error{}), http.StatusUnprocessableEntity, api.CodeConfig},
	}

	for name, c := range cases {
		if status, code := classify(c.err); status != c.status || code != c.code {
			t.Errorf("%s: %d %s, want %d %s", name, status, code, c.status, c.code)
		}

		if got := errorCode(c.err); got != c.code {
			t.Errorf("%s: journal code %s, want %s", name, got, c.code)
		}
	}
}

func TestMillis(t *testing.T) {
	cfg := loadConfig(t, "[daemon]\nidle_exit_ms = 400\n")

	if got := millis(cfg, "daemon.idle_exit_ms"); got != 400*time.Millisecond {
		t.Errorf("millis = %v, want 400ms", got)
	}
}

func TestLoadedConfigRoot(t *testing.T) {
	cfg := config.Defaults()
	state := &loadedConfig{cfg: cfg, git: projcfg.ExecGit{Bin: "git"}}
	repo, other, foreign := repoWithCommit(t), repoWithCommit(t), repoWithCommit(t)
	scope := api.Scope{ProjectDir: repo, ExtraDirs: []string{filepath.Dir(other)}}
	store := trust.Open(filepath.Join(t.TempDir(), "trust.json"))

	resolve := func() *api.EffectiveConfig {
		t.Helper()

		eff, err := projcfg.Resolve(context.Background(), cfg, store, state.git, repo)
		if err != nil {
			t.Fatal(err)
		}

		return eff
	}

	if root, err := state.root(context.Background(), resolve(), scope, ""); err != nil || root != repo {
		t.Errorf("no root: %q, %v; want the session's repository %s", root, err, repo)
	}

	// The marks of another tree join those of the session.
	put(t, other, "vault/x.txt", "lantern\n")
	put(t, other, ".aidevassist.toml", "[data_classes]\nc3 = [\"vault\"]\n")

	eff := resolve()
	if root, err := state.root(context.Background(), eff, scope, other); err != nil || root != other {
		t.Fatalf("root below an extra directory: %q, %v; want %s", root, err, other)
	}

	if reason := projcfg.Rules(eff).RefuseNamed(other, dataclass.C3, "vault/x.txt"); reason == "" {
		t.Error("the data classes of the root were not added")
	}

	var reqErr *requestError
	if _, err := state.root(context.Background(), resolve(), api.Scope{ProjectDir: repo}, foreign); !errors.As(err, &reqErr) || reqErr.code != api.CodeScope {
		t.Errorf("foreign root: %v, want a scope error", err)
	}

	// A broken project file of the root ends the call.
	put(t, other, ".aidevassist.toml", "[data_classes]\nc9 = [\"vault\"]\n")

	var cfgErr *projcfg.Error
	if _, err := state.root(context.Background(), resolve(), scope, other); !errors.As(err, &cfgErr) {
		t.Errorf("broken project file of the root: %v, want a *projcfg.Error", err)
	}
}
