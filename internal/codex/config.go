package codex

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"

	"github.com/fmotalleb/clirelay-companion/internal/files"
	"github.com/fmotalleb/clirelay-companion/internal/vault"
	"github.com/pelletier/go-toml/v2"
	"github.com/pelletier/go-toml/v2/unstable"
)

const ProfileName = "clirelay"
const begin = "# Begin cliagent provider\n"
const end = "# End cliagent provider\n"

func Home() (string, error) {
	if dir := os.Getenv("CODEX_HOME"); dir != "" {
		return filepath.Abs(dir)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".codex"), nil
}

var validName = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)

func ValidateProfile(name string) error {
	switch name {
	case "openai", "ollama", "lmstudio", "amazon-bedrock", "amazon-bedrock-runtime", "gcp":
		return errors.New("that name is reserved for a built-in Codex provider, choose another --profile")
	}
	return validateFilename(name)
}

func validateFilename(name string) error {
	if !validName.MatchString(name) || !filepath.IsLocal(name+".config.toml") || len(name) > 240 {
		return errors.New("use letters, digits, underscores or hyphens for the Codex profile name")
	}
	return nil
}

func Profile(state *vault.CodexState) string {
	if state != nil && state.Profile != "" {
		return state.Profile
	}
	return ProfileName
}

func profilePath(state *vault.CodexState) string {
	return filepath.Join(state.Home, Profile(state)+".config.toml")
}

func path(state *vault.CodexState) string {
	name := "config.toml"
	if state.Mode == "cli" {
		return profilePath(state)
	}
	return filepath.Join(state.Home, name)
}

func file(path string) ([]byte, os.FileMode, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, 0600, nil
	}
	if err != nil {
		return nil, 0, err
	}
	if !info.Mode().IsRegular() || info.Size() > 4<<20 {
		return nil, 0, errors.New("Codex configuration must be a regular TOML file under 4 MiB")
	}
	raw, err := os.ReadFile(path)
	return raw, info.Mode().Perm(), err
}

func document(raw []byte) (map[string]any, error) {
	doc := make(map[string]any)
	if err := toml.Unmarshal(raw, &doc); err != nil {
		return nil, errors.New("Codex configuration contains invalid TOML")
	}
	return doc, nil
}

func provider(state *vault.CodexState) map[string]any {
	name := state.ProviderName
	if name == "" {
		// Reproduce the exact managed block written before shared naming.
		name = "CLIRelay Companion"
	}
	return map[string]any{
		"name": name, "base_url": state.Gateway, "wire_api": "responses",
		"env_key": "CLIRELAY_API_KEY", "requires_openai_auth": false,
	}
}

func block(state *vault.CodexState) []byte {
	raw, _ := toml.Marshal(provider(state))
	return []byte(begin + "[model_providers." + state.ProviderID + "]\n" + string(raw) + end)
}

func profile(state *vault.CodexState) []byte {
	raw, _ := toml.Marshal(map[string]string{"model_provider": state.ProviderID, "model": state.Model})
	if state.Mode == "both" {
		return raw
	}
	return append(raw, block(state)...)
}

func providerIn(doc map[string]any, id string) any {
	table, _ := doc["model_providers"].(map[string]any)
	return table[id]
}

func stringSetting(doc map[string]any, key string) (*string, error) {
	if value, ok := doc[key]; ok {
		s, ok := value.(string)
		if !ok {
			return nil, errors.New("Codex model or model_provider uses an unsupported setting type")
		}
		return &s, nil
	}
	return nil, nil
}

func Plan(state *vault.CodexState) error {
	_, err := Prepare(nil, state)
	return err
}

func usesProfile(state *vault.CodexState) bool {
	// Older releases only created a profile file in CLI-only mode.
	return state.Mode == "cli" || state.Mode == "both" && state.Profile != ""
}

func active(state *vault.CodexState) bool {
	// Older desktop registrations deliberately left the root settings alone.
	return state.Mode == "both" || state.ActiveDefaults
}

// Users of earlier versions may already have fixed the trailing slash.
// Accept only the known provider content with either spelling of that URL.
func installedState(raw []byte, state *vault.CodexState) *vault.CodexState {
	if strings.HasSuffix(state.Gateway, "/v1") {
		fixed := *state
		fixed.Gateway += "/"
		if bytes.Contains(raw, block(&fixed)) {
			return &fixed
		}
	}
	return state
}

func Status(state *vault.CodexState) error {
	raw, _, err := file(path(state))
	if err != nil {
		return err
	}
	state = installedState(raw, state)
	if usesProfile(state) {
		p, _, err := file(profilePath(state))
		if err != nil {
			return err
		}
		if !bytes.Equal(p, profile(state)) {
			return errors.New("the managed Codex profile is missing or changed")
		}
		if state.Mode == "cli" {
			return nil
		}
	}
	doc, err := document(raw)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(providerIn(doc, state.ProviderID), provider(state)) || bytes.Count(raw, block(state)) != 1 {
		return errors.New("the managed Codex provider is missing or changed")
	}
	if (state.Mode == "desktop" || state.Mode == "both") && (doc["model"] != state.Model || doc["model_provider"] != state.ProviderID) {
		return errors.New("the active Codex defaults have changed")
	}
	return nil
}

// Change retains the original bytes until all destinations and the vault
// have been updated. Nothing is written during Prepare.
type Change struct {
	name          string
	mode          os.FileMode
	before, after []byte
}

type Changes []*Change

func (changes *Changes) get(name string) (*Change, error) {
	for _, change := range *changes {
		if change.name == name {
			return change, nil
		}
	}
	raw, mode, err := file(name)
	if err != nil {
		return nil, err
	}
	change := &Change{name: name, mode: mode, before: raw, after: raw}
	*changes = append(*changes, change)
	return change, nil
}

// Prepare removes the previous managed settings in memory before planning
// the replacement. This also migrates old /v1 blocks and desktop registrations.
func Prepare(old, next *vault.CodexState) (Changes, error) {
	var changes Changes
	if old != nil {
		// Legacy CLI filenames could use names reserved for built-in providers.
		if err := validateFilename(Profile(old)); err != nil {
			return nil, err
		}
		if usesProfile(old) {
			p, err := changes.get(profilePath(old))
			if err != nil {
				return nil, err
			}
			if p.after != nil && !bytes.Equal(p.after, profile(installedState(p.after, old))) {
				return nil, errors.New("the Codex profile has changed outside cliagent")
			}
			p.after = nil
		}
		if old.Mode != "cli" {
			base, err := changes.get(path(old))
			if err != nil {
				return nil, err
			}
			base.after, err = transformed(base.after, installedState(base.after, old), true)
			if err != nil {
				return nil, err
			}
		}
	}
	if next == nil {
		return changes, nil
	}
	next.Profile = Profile(next)
	if err := ValidateProfile(next.Profile); err != nil {
		return nil, err
	}
	next.ProviderID, next.ProviderName = next.Profile, next.Profile
	next.Gateway = strings.TrimRight(next.Gateway, "/") + "/"
	next.ActiveDefaults = next.Mode != "cli"
	base, err := changes.get(filepath.Join(next.Home, "config.toml"))
	if err != nil {
		return nil, err
	}
	doc, err := document(base.after)
	if err != nil {
		return nil, err
	}
	if providerIn(doc, next.ProviderID) != nil || bytes.Contains(base.after, []byte(begin)) {
		return nil, errors.New("the Codex provider ID or marker already exists in user configuration")
	}
	if next.ActiveDefaults {
		next.BeforeModel, err = stringSetting(doc, "model")
		if err != nil {
			return nil, err
		}
		next.BeforeProvider, err = stringSetting(doc, "model_provider")
		if err != nil {
			return nil, err
		}
		base.after, err = transformed(base.after, next, false)
		if err != nil {
			return nil, err
		}
	}
	if usesProfile(next) {
		p, err := changes.get(profilePath(next))
		if err != nil {
			return nil, err
		}
		if p.after != nil {
			return nil, fmt.Errorf("profile %q already exists, choose another --profile", Profile(next))
		}
		p.after = profile(next)
	}
	return changes, nil
}

func (c *Change) write(from, to []byte) error {
	if bytes.Equal(from, to) && (from == nil) == (to == nil) {
		return nil
	}
	current, _, err := file(c.name)
	if err != nil {
		return err
	}
	if !bytes.Equal(current, from) || (current == nil) != (from == nil) {
		return errors.New("Codex configuration changed while updating it")
	}
	if to == nil {
		return os.Remove(c.name)
	}
	if err := os.MkdirAll(filepath.Dir(c.name), 0700); err != nil {
		return err
	}
	return files.Write(c.name, to, c.mode)
}

func (changes Changes) Commit() error {
	for i, c := range changes {
		if err := c.write(c.before, c.after); err != nil {
			return errors.Join(err, changes[:i].Rollback())
		}
	}
	return nil
}

func (changes Changes) Rollback() error {
	var result error
	for i := len(changes) - 1; i >= 0; i-- {
		c := changes[i]
		result = errors.Join(result, c.write(c.after, c.before))
	}
	return result
}

func Apply(state *vault.CodexState, restore bool) error {
	var changes Changes
	var err error
	if restore {
		changes, err = Prepare(state, nil)
	} else {
		changes, err = Prepare(nil, state)
	}
	if err != nil {
		return err
	}
	return changes.Commit()
}

func transformed(raw []byte, state *vault.CodexState, restore bool) ([]byte, error) {
	doc, err := document(raw)
	if err != nil {
		return nil, err
	}
	existing := providerIn(doc, state.ProviderID)
	managed := block(state)
	if existing != nil && (!reflect.DeepEqual(existing, provider(state)) || bytes.Count(raw, managed) != 1) {
		return nil, errors.New("the managed Codex provider has changed outside cliagent")
	}
	next := bytes.Clone(raw)
	if restore && existing != nil {
		next = bytes.Replace(next, managed, nil, 1)
	}
	if active(state) {
		model, err := stringSetting(doc, "model")
		if err != nil {
			return nil, err
		}
		selected, err := stringSetting(doc, "model_provider")
		if err != nil {
			return nil, err
		}
		changes := map[string]*string{"model": &state.Model, "model_provider": &state.ProviderID}
		if restore {
			// Preserve any defaults the user or the desktop app has since changed.
			changes = make(map[string]*string)
			if model != nil && *model == state.Model {
				changes["model"] = state.BeforeModel
			}
			if selected != nil && *selected == state.ProviderID {
				changes["model_provider"] = state.BeforeProvider
			}
		}
		next, err = updateRoot(next, changes)
		if err != nil {
			return nil, err
		}
	}
	if !restore && existing == nil {
		if bytes.Contains(raw, []byte(begin)) {
			return nil, errors.New("unexpected cliagent marker in Codex configuration")
		}
		if len(next) > 0 && next[len(next)-1] != '\n' {
			next = append(next, '\n')
		}
		next = append(next, managed...)
	}
	if _, err := document(next); err != nil {
		return nil, err
	}
	return next, nil
}

type edit struct {
	start, end int
	value      []byte
}

// Update just the top-level string tokens, keeping user tables and comments intact.
func updateRoot(raw []byte, wanted map[string]*string) ([]byte, error) {
	var p unstable.Parser
	p.Reset(raw)
	var edits []edit
	seen := make(map[string]bool)
	for p.NextExpression() {
		node := p.Expression()
		if node.Kind == unstable.Table || node.Kind == unstable.ArrayTable {
			break
		}
		if node.Kind != unstable.KeyValue {
			continue
		}
		keys := node.Key()
		if !keys.Next() {
			continue
		}
		key := keys.Node()
		name := string(key.Data)
		start := int(key.Raw.Offset)
		value, ok := wanted[name]
		if !ok {
			continue
		}
		v := node.Value()
		if keys.Next() || v.Kind != unstable.String {
			return nil, errors.New("unsupported Codex top-level model setting")
		}
		seen[name] = true
		last := int(v.Raw.Offset + v.Raw.Length)
		if value == nil {
			edits = append(edits, edit{start, last, nil})
		} else if string(v.Data) != *value {
			encoded, _ := toml.Marshal(map[string]string{"v": *value})
			encoded = bytes.TrimSuffix(bytes.TrimPrefix(encoded, []byte("v = ")), []byte("\n"))
			edits = append(edits, edit{int(v.Raw.Offset), last, encoded})
		}
	}
	if p.Error() != nil {
		return nil, errors.New("invalid Codex configuration")
	}
	sort.Slice(edits, func(i, j int) bool { return edits[i].start > edits[j].start })
	for _, change := range edits {
		raw = bytes.Join([][]byte{raw[:change.start], change.value, raw[change.end:]}, nil)
	}
	add := make(map[string]string)
	for k, v := range wanted {
		if !seen[k] && v != nil {
			add[k] = *v
		}
	}
	if len(add) > 0 {
		encoded, err := toml.Marshal(add)
		if err != nil {
			return nil, fmt.Errorf("could not encode Codex settings")
		}
		raw = append(encoded, raw...)
	}
	return raw, nil
}

func ValidMode(mode string) bool { return mode == "cli" || mode == "desktop" || mode == "both" }

func Guidance(state *vault.CodexState) string {
	switch state.Mode {
	case "cli":
		return "Run codex --profile " + Profile(state) + "."
	case "desktop":
		return "Restart the desktop app and start a new chat."
	default:
		return "Restart the desktop app and start a new chat. You can also run codex --profile " + Profile(state) + "."
	}
}
