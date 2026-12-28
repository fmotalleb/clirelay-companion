package codex

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"

	"github.com/fmotalleb/clirelay-companion/internal/files"
	"github.com/fmotalleb/clirelay-companion/internal/vault"
	"github.com/pelletier/go-toml/v2"
	"github.com/pelletier/go-toml/v2/unstable"
)

const ProviderID = "clirelay-companion"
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

func path(state *vault.CodexState) string {
	name := "config.toml"
	if state.Mode == "cli" {
		name = ProfileName + ".config.toml"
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
	return map[string]any{
		"name": "CLIRelay Companion", "base_url": state.Gateway, "wire_api": "responses",
		"env_key": "CLIRELAY_API_KEY", "requires_openai_auth": false,
	}
}

func block(state *vault.CodexState) []byte {
	raw, _ := toml.Marshal(provider(state))
	return []byte(begin + "[model_providers." + state.ProviderID + "]\n" + string(raw) + end)
}

func profile(state *vault.CodexState) []byte {
	raw, _ := toml.Marshal(map[string]string{"model_provider": state.ProviderID, "model": state.Model})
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
	raw, _, err := file(path(state))
	if err != nil {
		return err
	}
	if state.Mode == "cli" {
		if raw != nil {
			return errors.New("the clirelay Codex profile already exists")
		}
		base, _, err := file(filepath.Join(state.Home, "config.toml"))
		if err != nil {
			return err
		}
		doc, err := document(base)
		if err != nil {
			return err
		}
		if providerIn(doc, state.ProviderID) != nil {
			return errors.New("the Codex provider ID already exists in user configuration")
		}
		return nil
	}
	doc, err := document(raw)
	if err != nil {
		return err
	}
	if providerIn(doc, state.ProviderID) != nil || bytes.Contains(raw, []byte(begin)) {
		return errors.New("the Codex provider ID or marker already exists")
	}
	if state.Mode == "both" {
		state.BeforeModel, err = stringSetting(doc, "model")
		if err != nil {
			return err
		}
		state.BeforeProvider, err = stringSetting(doc, "model_provider")
		if err != nil {
			return err
		}
	}
	_, err = transformed(raw, state, false)
	return err
}

func Status(state *vault.CodexState) error {
	raw, _, err := file(path(state))
	if err != nil {
		return err
	}
	if state.Mode == "cli" {
		if !bytes.Equal(raw, profile(state)) {
			return errors.New("the managed Codex profile is missing or changed")
		}
		return nil
	}
	doc, err := document(raw)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(providerIn(doc, state.ProviderID), provider(state)) || bytes.Count(raw, block(state)) != 1 {
		return errors.New("the managed Codex provider is missing or changed")
	}
	if state.Mode == "both" && (doc["model"] != state.Model || doc["model_provider"] != state.ProviderID) {
		return errors.New("the active Codex defaults have changed")
	}
	return nil
}

func Preview(state *vault.CodexState, restore bool) error {
	raw, _, err := file(path(state))
	if err != nil {
		return err
	}
	if state.Mode == "cli" {
		if raw != nil && !bytes.Equal(raw, profile(state)) {
			return errors.New("the Codex profile has changed outside cliagent")
		}
		return nil
	}
	_, err = transformed(raw, state, restore)
	return err
}

func Apply(state *vault.CodexState, restore bool) error {
	name := path(state)
	old, mode, err := file(name)
	if err != nil {
		return err
	}
	var next []byte
	if state.Mode == "cli" {
		if old != nil && !bytes.Equal(old, profile(state)) {
			return errors.New("the Codex profile has changed outside cliagent")
		}
		if !restore {
			next = profile(state)
		}
	} else {
		next, err = transformed(old, state, restore)
		if err != nil {
			return err
		}
	}
	if bytes.Equal(old, next) {
		return nil
	}
	current, _, err := file(name)
	if err != nil {
		return err
	}
	if !bytes.Equal(old, current) {
		return errors.New("Codex configuration changed while updating it")
	}
	if state.Mode == "cli" && restore {
		return os.Remove(name)
	}
	if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
		return err
	}
	return files.Write(name, next, mode)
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
	if state.Mode == "both" {
		model, err := stringSetting(doc, "model")
		if err != nil {
			return nil, err
		}
		selected, err := stringSetting(doc, "model_provider")
		if err != nil {
			return nil, err
		}
		if !matchesEither(model, state.BeforeModel, &state.Model) || !matchesEither(selected, state.BeforeProvider, &state.ProviderID) {
			return nil, errors.New("Codex model or provider changed outside cliagent")
		}
		changes := map[string]*string{"model": &state.Model, "model_provider": &state.ProviderID}
		if restore {
			changes = map[string]*string{"model": state.BeforeModel, "model_provider": state.BeforeProvider}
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

func matchesEither(got, before, managed *string) bool {
	return reflect.DeepEqual(got, before) || reflect.DeepEqual(got, managed)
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
	var message string
	switch state.Mode {
	case "cli":
		message = "Run codex --profile " + ProfileName + "."
	case "desktop":
		message = "Select CLIRelay Companion in the desktop app's Model Providers & Gateways settings. Use model " + state.Model + "."
	default:
		message = "Start a new Codex CLI session or desktop chat to use the shared provider."
	}
	return strings.TrimSpace(message + " Sign out of your OS session and sign back in first so Codex can inherit the new environment variable.")
}
