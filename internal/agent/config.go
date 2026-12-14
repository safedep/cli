package agent

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

const safedepMCPKey = "safedep"

// mcpServerEntry is the JSON shape written under mcpServers.safedep.
type mcpServerEntry struct {
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers,omitempty"`
}

// writeMCPConfig writes the SafeDep MCP server entry into the JSON config file at path.
// Creates the file if absent. Preserves all other keys. Write is atomic.
func writeMCPConfig(path string, cfg MCPConfig) error {
	data, err := readJSONFile(path)
	if err != nil {
		return err
	}

	servers, err := ensureMCPServers(data)
	if err != nil {
		return err
	}

	servers[safedepMCPKey] = mcpServerEntry(cfg)
	data["mcpServers"] = servers

	return writeJSONFile(path, data)
}

// removeMCPConfig deletes the SafeDep MCP server entry from the config file at path.
// No-op if the file or the entry does not exist.
func removeMCPConfig(path string) error {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if len(raw) == 0 {
		return nil
	}

	var data map[string]any
	if err := json.Unmarshal(raw, &data); err != nil {
		return fmt.Errorf("agent: parse %s: %w", path, err)
	}

	servers, ok := data["mcpServers"].(map[string]any)
	if !ok {
		return nil
	}

	delete(servers, safedepMCPKey)
	data["mcpServers"] = servers

	return writeJSONFile(path, data)
}

// mcpEntryConfigured reports whether the SafeDep entry exists under
// rootKey.safedep in the JSON config file at path. Returns false (no error)
// when the file is absent or empty. rootKey is the agent-specific container
// key (e.g. "mcpServers", "servers", "mcp").
func mcpEntryConfigured(path, rootKey string) (bool, error) {
	raw, err := rawMCPEntry(path, rootKey)
	return raw != nil, err
}

// mcpEntry returns the URL and headers of the SafeDep entry under
// rootKey.safedep in the JSON config file at path, or nil when there is none.
// It reads the url key. An agent that names the URL another way decodes its
// own entry with decodeMCPEntry.
func mcpEntry(path, rootKey string) (*MCPConfig, error) {
	var entry mcpServerEntry
	found, err := decodeMCPEntry(path, rootKey, &entry)
	if !found || err != nil {
		return nil, err
	}
	cfg := MCPConfig(entry)
	return &cfg, nil
}

// decodeMCPEntry decodes the SafeDep entry under rootKey.safedep in the JSON
// config file at path into entry. It reports false when there is none.
func decodeMCPEntry(path, rootKey string, entry any) (bool, error) {
	raw, err := rawMCPEntry(path, rootKey)
	if raw == nil || err != nil {
		return false, err
	}
	if err := json.Unmarshal(raw, entry); err != nil {
		return false, fmt.Errorf("agent: parse the SafeDep entry in %s: %w", path, err)
	}
	return true, nil
}

// rawMCPEntry returns the SafeDep entry under rootKey.safedep in the JSON
// config file at path, or nil when the file, the container or the entry is
// absent. Server bodies are decoded as json.RawMessage so only the structure
// needed to find the entry is parsed.
func rawMCPEntry(path, rootKey string) (json.RawMessage, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 {
		return nil, nil
	}

	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("agent: parse %s: %w", path, err)
	}

	container, ok := doc[rootKey]
	if !ok {
		return nil, nil
	}

	var servers map[string]json.RawMessage
	if err := json.Unmarshal(container, &servers); err != nil {
		return nil, fmt.Errorf("agent: parse %s: %w", path, err)
	}

	return servers[safedepMCPKey], nil
}

// setMCPHeaders sets headers in the SafeDep entry under rootKey.safedep in the
// JSON config file at path. It keeps every other key of the file and of the
// entry, such as a setting that the person changed, so a new API key does not
// undo it.
func setMCPHeaders(path, rootKey string, headers map[string]string) error {
	data, err := readJSONFile(path)
	if err != nil {
		return err
	}
	servers, _ := data[rootKey].(map[string]any)
	entry, ok := servers[safedepMCPKey].(map[string]any)
	if !ok {
		return fmt.Errorf("agent: %s has no SafeDep entry under %s", path, rootKey)
	}
	h, _ := entry["headers"].(map[string]any)
	if h == nil {
		h = map[string]any{}
	}
	for k, v := range headers {
		h[k] = v
	}
	entry["headers"] = h
	return writeJSONFile(path, data)
}

// readJSONFile reads and unmarshals a JSON file. Returns an empty map when
// the file does not exist or is empty so the caller can create one from scratch.
func readJSONFile(path string) (map[string]any, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return make(map[string]any), nil
	}
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 {
		return make(map[string]any), nil
	}

	// UseNumber keeps each number of the file as written. A float64 would
	// round a large integer of another tool when the file is written back.
	var data map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&data); err != nil {
		return nil, fmt.Errorf("agent: parse %s: %w", path, err)
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("agent: parse %s: data after the JSON object", path)
	}

	return data, nil
}

// ensureMCPServers returns the mcpServers sub-map from data, creating it if
// absent. Returns an error when the existing value is not a JSON object.
func ensureMCPServers(data map[string]any) (map[string]any, error) {
	v, ok := data["mcpServers"]
	if !ok || v == nil {
		return make(map[string]any), nil
	}

	servers, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("agent: mcpServers is not an object")
	}

	return servers, nil
}

// writeJSONFile writes data as 2-space-indented JSON to path atomically by
// writing a temp file in the same directory and renaming it over the target.
func writeJSONFile(path string, data map[string]any) error {
	encoded, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return err
	}

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}

	tmp, err := os.CreateTemp(dir, ".safedep-mcp-*.json")
	if err != nil {
		return err
	}

	tmpName := tmp.Name()

	if _, err := tmp.Write(encoded); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}

	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}

	return os.Rename(tmpName, path)
}
