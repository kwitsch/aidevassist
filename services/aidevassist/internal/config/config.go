package config

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/BurntSushi/toml"
)

// Sources of an effective value in the daemon configuration.
const (
	SourceDefault = "default"
	SourceDaemon  = "daemon"
)

// Problem is one rejected key of a configuration file.
type Problem struct {
	Key string
	Err error
}

func (p Problem) Error() string { return fmt.Sprintf("%s: %v", p.Key, p.Err) }

// Config is the daemon configuration: the values set in the file on top of the schema defaults.
type Config struct {
	path string
	set  map[string]any
}

// DefaultPath returns the path of the daemon configuration file.
func DefaultPath() (string, error) {
	dir, err := xdgDir("XDG_CONFIG_HOME", ".config")
	if err != nil {
		return "", err
	}

	return filepath.Join(dir, "aidevassist", "config.toml"), nil
}

// StateDir returns the directory for the daemon's state, such as the trust store.
func StateDir() (string, error) {
	dir, err := xdgDir("XDG_STATE_HOME", filepath.Join(".local", "state"))
	if err != nil {
		return "", err
	}

	return filepath.Join(dir, "aidevassist"), nil
}

func xdgDir(env, fallback string) (string, error) {
	if dir := os.Getenv(env); filepath.IsAbs(dir) {
		return dir, nil
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("find the home directory: %w", err)
	}

	return filepath.Join(home, fallback), nil
}

// Defaults returns the configuration of a machine without a configuration file.
func Defaults() *Config {
	return &Config{set: map[string]any{}}
}

// Load reads the configuration file and rejects it if any key is unknown or invalid.
// A missing file yields the defaults.
func Load(path string) (*Config, error) {
	cfg, problems, err := LoadLenient(path)
	if err != nil {
		return nil, err
	}

	if len(problems) > 0 {
		errs := make([]error, 0, len(problems))
		for _, p := range problems {
			errs = append(errs, p)
		}

		return nil, fmt.Errorf("%s: %w", path, errors.Join(errs...))
	}

	return cfg, nil
}

// LoadLenient reads the configuration file and returns the valid keys together with the rejected
// ones. Only an unreadable file or a TOML syntax error is an error.
func LoadLenient(path string) (*Config, []Problem, error) {
	cfg := &Config{path: path, set: map[string]any{}}

	tree, err := readTree(path)
	if err != nil {
		return nil, nil, err
	}

	flat := Flatten(tree)

	var problems []Problem

	for _, name := range slices.Sorted(maps.Keys(flat)) {
		k, ok := Lookup(name)
		if !ok {
			problems = append(problems, Problem{Key: displayKey(name), Err: errors.New("unknown key")})

			continue
		}

		v, err := Coerce(k, flat[name])
		if err == nil {
			err = InRange(k, v)
		}

		if err != nil {
			problems = append(problems, Problem{Key: name, Err: err})

			continue
		}

		cfg.set[name] = v
	}

	return cfg, problems, nil
}

// displayKey returns name, quoted by strconv.Quote when it contains a control character, so that it fits on one output line.
func displayKey(name string) string {
	if strings.ContainsFunc(name, unicode.IsControl) {
		return strconv.Quote(name)
	}

	return name
}

// readTree reads the configuration file. Only a missing directory entry is "no file": a link whose
// target does not exist is an error, so that the daemon never falls back to the defaults for it.
func readTree(path string) (map[string]any, error) {
	if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
		return map[string]any{}, nil
	}

	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("read configuration: %s is a link to a file that does not exist", path)
	}

	if err != nil {
		return nil, fmt.Errorf("read configuration: %w", err)
	}

	tree, err := ParseTOML(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}

	return tree, nil
}

// ParseTOML decodes a configuration file. Its error names the line and, if it is a key of the schema, the key;
// it never quotes the text, which may hold a token.
func ParseTOML(data []byte) (map[string]any, error) {
	tree := map[string]any{}

	err := toml.Unmarshal(data, &tree)
	if err == nil {
		return tree, nil
	}

	var syntax toml.ParseError
	if !errors.As(err, &syntax) {
		return nil, errors.New("invalid TOML syntax")
	}

	if _, ok := Lookup(syntax.LastKey); ok {
		return nil, fmt.Errorf("invalid TOML syntax at line %d (key %s)", syntax.Position.Line, syntax.LastKey)
	}

	return nil, fmt.Errorf("invalid TOML syntax at line %d", syntax.Position.Line)
}

// twice is the value Flatten gives a dotted name that the file defines more than once. Coerce
// refuses it, so the key is reported and none of its values applies.
type twice struct{}

// Flatten turns nested TOML tables into dotted keys. A name that the file defines more than once,
// in the quoted form ("llm.url" = ...) and in the nested one, gets a value that Coerce refuses.
func Flatten(tree map[string]any) map[string]any {
	flat := map[string]any{}
	flatten("", tree, flat)

	return flat
}

func flatten(prefix string, tree, flat map[string]any) {
	for name, v := range tree {
		if sub, ok := v.(map[string]any); ok {
			flatten(prefix+name+".", sub, flat)

			continue
		}

		if _, ok := flat[prefix+name]; ok {
			v = twice{}
		}

		flat[prefix+name] = v
	}
}

// Path returns the file this configuration was loaded from.
func (c *Config) Path() string { return c.path }

// IsSet reports whether the file sets the key explicitly.
func (c *Config) IsSet(name string) bool {
	_, ok := c.set[name]

	return ok
}

// Source returns where the effective value of the key comes from.
func (c *Config) Source(name string) string {
	if c.IsSet(name) {
		return SourceDaemon
	}

	return SourceDefault
}

// Get returns the effective value of a schema key. It panics on a name that is not in the schema.
func (c *Config) Get(name string) any {
	if v, ok := c.set[name]; ok {
		return v
	}

	k, ok := Lookup(name)
	if !ok {
		panic("config: unknown key " + name)
	}

	return k.Default
}

// typed returns the effective value of a schema key as a T. Like Get it panics on a mistake of the
// caller: here a key of another kind.
func typed[T any](c *Config, name string) T {
	v := c.Get(name)

	x, ok := v.(T)
	if !ok {
		panic(fmt.Sprintf("config: key %s is %T, not %T", name, v, x))
	}

	return x
}

// String returns a string key.
func (c *Config) String(name string) string { return typed[string](c, name) }

// Int returns an integer key.
func (c *Config) Int(name string) int64 { return typed[int64](c, name) }

// Float returns a float key.
func (c *Config) Float(name string) float64 { return typed[float64](c, name) }

// Bool returns a boolean key.
func (c *Config) Bool(name string) bool { return typed[bool](c, name) }

// Strings returns a list key.
func (c *Config) Strings(name string) []string { return typed[[]string](c, name) }

// Missing returns the keys that must be set explicitly and are not: the required keys (decide.url
// only while decide.backend is typesafe), llm.url once loop.backend or an advise that is switched on
// selects the external endpoint, embed.url for the local plan mode, and the model of opencode_run
// once a key selects that backend.
func (c *Config) Missing() []Key {
	var missing []Key

	for _, k := range schema {
		if c.needs(k) && !c.given(k.Name) {
			missing = append(missing, k)
		}
	}

	return missing
}

// needs reports whether k must be set explicitly under the current values.
func (c *Config) needs(k Key) bool {
	switch k.Name {
	case "decide.url":
		return c.String("decide.backend") == backendTypesafe
	case "embed.url":
		return c.String("explore.plan.mode") == planLocal
	case "llm.url":
		return c.String("loop.backend") == backendExternal ||
			(c.String("advise.backend") == backendExternal && c.String("advise.mode") != "off")
	case "decide.opencode_run.model":
		return c.opencodeNeeds("decide.")
	case "loop.opencode_run.model":
		return c.opencodeNeeds("loop.") || c.opencodeNeeds("explore.")
	case "advise.opencode_run.model":
		return c.opencodeNeeds("advise.")
	}

	return k.Required
}

// given reports whether a needed key has a value. A model of opencode_run has no default, so an
// empty one is missing even when the file sets it.
func (c *Config) given(name string) bool {
	if strings.HasSuffix(name, ".opencode_run.model") {
		return c.String(name) != ""
	}

	return c.IsSet(name)
}

// opencodeNeeds reports whether a key under group (such as "loop.") selects opencode_run.
func (c *Config) opencodeNeeds(group string) bool {
	return slices.ContainsFunc(c.Selecting(backendOpencode), func(key string) bool {
		return strings.HasPrefix(key, group)
	})
}

// Selecting returns, in schema order, the keys that select backend (claude_p or opencode_run) under
// the current values. A key that has no effect under the current values selects nothing.
func (c *Config) Selecting(backend string) []string {
	var keys []string

	for _, k := range schema {
		if c.selects(k.Name) && c.String(k.Name) == backend {
			keys = append(keys, k.Name)
		}
	}

	return keys
}

// selects reports whether the key chooses a backend that is used under the current values.
func (c *Config) selects(name string) bool {
	switch name {
	case "decide.backend", "loop.backend", "explore.plan.mode", "explore.concept.mode":
		return true
	case "decide.fallback":
		return c.String("decide.backend") == backendTypesafe
	case "loop.fallback":
		return c.String("loop.backend") == backendExternal
	case "advise.backend":
		return c.String("advise.mode") != "off"
	case "advise.fallback":
		return c.String("advise.mode") != "off" && c.String("advise.backend") == backendExternal
	}

	return false
}

// DecideExternal reports whether a decision request can leave this machine for a recipient other
// than Claude: a remote decide.url, or opencode as the backend or the fallback that is in use.
func (c *Config) DecideExternal() bool {
	return c.DecideRemote() || c.opencodeNeeds("decide.")
}

// DecideEgress reports whether requests to decide.url pass the egress check: decide.egress decides
// for the typesafe backend, and auto checks unless the host of decide.url is a loopback address.
func (c *Config) DecideEgress() bool {
	if c.String("decide.backend") != backendTypesafe {
		return false
	}

	switch c.String("decide.egress") {
	case "on":
		return true
	case "off":
		return false
	}

	return c.DecideRemote()
}

// DecideRemote reports whether decision requests go to a decide.url on another machine.
func (c *Config) DecideRemote() bool {
	return c.String("decide.backend") == backendTypesafe && !loopback(c.String("decide.url"))
}

// EmbedRemote reports whether embed.url is on another machine.
func (c *Config) EmbedRemote() bool { return !loopback(c.String("embed.url")) }

// loopback reports whether the host of raw is localhost or a loopback IP address. No name is
// resolved; anything that is not clearly loopback is not.
func loopback(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}

	host := u.Hostname()
	if strings.EqualFold(host, "localhost") {
		return true
	}

	ip := net.ParseIP(host)

	return ip != nil && ip.IsLoopback()
}
