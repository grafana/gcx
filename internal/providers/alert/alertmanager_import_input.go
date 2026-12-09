package alert

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	yamlv3 "gopkg.in/yaml.v3"
)

// Top-level keys of a Mimir/Cortex Alertmanager user configuration. A plain
// Alertmanager configuration has neither.
const (
	userConfigAlertmanagerKey = "alertmanager_config"
	userConfigTemplatesKey    = "template_files"
)

// alertmanagerImportFileLimit caps input at 10 MiB before parsing, as rule imports do.
const alertmanagerImportFileLimit = 10 << 20

// readAlertmanagerUserConfig reads the import input from file, or from stdin
// when file is "-", and adds the template files at templatePaths.
//
// The input is one of two formats:
//   - a Mimir/Cortex user configuration, which has alertmanager_config (the
//     Alertmanager configuration as a string) and optional template_files.
//     This is what Mimir's GET /api/v1/alerts returns. It is used as it is.
//   - a plain Alertmanager configuration (route, receivers, ...). Its bytes
//     are sent unchanged as alertmanager_config.
//
// Duplicate template keys are an error. If an alias key repeats a template
// name, the last value wins. The decoder skips null template keys.
func readAlertmanagerUserConfig(file string, stdin io.Reader, templatePaths []string) (AlertmanagerUserConfig, error) {
	data, err := readImportInput(file, stdin)
	if err != nil {
		return AlertmanagerUserConfig{}, err
	}

	cfg, err := parseAlertmanagerUserConfig(data, false)
	if err != nil {
		return AlertmanagerUserConfig{}, fmt.Errorf("%s: %w", importInputName(file), err)
	}

	if err := addTemplateFiles(&cfg, importInputName(file), templatePaths); err != nil {
		return AlertmanagerUserConfig{}, err
	}
	return cfg, nil
}

// readImportInput returns the raw bytes of file, or of stdin when file is "-".
// It does not use providers.ReadFileOrStdin because that function parses YAML,
// but a plain Alertmanager configuration must remain byte-for-byte unchanged.
func readImportInput(file string, stdin io.Reader) ([]byte, error) {
	if file == "" {
		return nil, errors.New("--filename is required (use - to read from stdin)")
	}

	reader := stdin
	if file != "-" {
		f, err := os.Open(file)
		if err != nil {
			return nil, fmt.Errorf("failed to open file %s: %w", file, err)
		}
		defer f.Close()
		reader = f
	}

	data, err := readBoundedAlertmanagerImportInput(reader, importInputName(file), "input")
	if err != nil {
		return nil, err
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, errors.New("input is empty")
	}
	return data, nil
}

func readBoundedAlertmanagerImportInput(reader io.Reader, source, readSubject string) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(reader, alertmanagerImportFileLimit+1))
	if err != nil {
		return nil, fmt.Errorf("failed to read %s: %w", readSubject, err)
	}
	if len(data) > alertmanagerImportFileLimit {
		return nil, fmt.Errorf("%s: input exceeds the %d MiB limit", source, alertmanagerImportFileLimit>>20)
	}
	return data, nil
}

// importInputName names the source of the input for an error message.
func importInputName(file string) string {
	if file == "-" {
		return "stdin"
	}
	return file
}

// parseAlertmanagerUserConfig detects the input format and returns the user
// configuration to send. When requireWrapper is true, empty or unwrapped
// input returns an empty configuration instead of a plain configuration.
func parseAlertmanagerUserConfig(data []byte, requireWrapper bool) (AlertmanagerUserConfig, error) {
	var root yamlv3.Node
	if err := yamlv3.Unmarshal(data, &root); err != nil {
		// Unlike scanner and parser diagnostics, the unknown-anchor error quotes input.
		if strings.HasPrefix(err.Error(), "yaml: unknown anchor '") {
			return AlertmanagerUserConfig{}, errors.New("failed to parse input: yaml: unknown anchor referenced")
		}
		return AlertmanagerUserConfig{}, fmt.Errorf("failed to parse input: %w", err)
	}
	if requireWrapper && len(root.Content) == 0 {
		return AlertmanagerUserConfig{}, nil
	}
	if len(root.Content) != 1 || root.Content[0].Kind != yamlv3.MappingNode {
		if requireWrapper && len(root.Content) == 1 && root.Content[0].ShortTag() == "!!null" {
			var value any
			if root.Decode(&value) == nil && value == nil {
				return AlertmanagerUserConfig{}, nil
			}
		}
		return AlertmanagerUserConfig{}, errors.New("input is not an object")
	}
	if err := checkAlertmanagerWrapperKeys(root.Content[0]); err != nil {
		return AlertmanagerUserConfig{}, fmt.Errorf("failed to parse input: %w", err)
	}

	var doc map[string]any
	docErr := root.Decode(&doc)
	_, hasConfig := doc[userConfigAlertmanagerKey]
	_, hasTemplates := doc[userConfigTemplatesKey]
	if docErr != nil {
		if duplicateErr := yamlDuplicateKeyError(docErr); duplicateErr != nil {
			return AlertmanagerUserConfig{}, fmt.Errorf("failed to parse input: %w", duplicateErr)
		}
		// A value error can stop the map decode before it reaches the wrapper keys.
		// Decode only the keys to detect the format without decoding the values.
		var fields map[string]yamlv3.Node
		if root.Decode(&fields) != nil {
			return AlertmanagerUserConfig{}, errors.New("failed to parse input")
		}
		_, hasConfig = fields[userConfigAlertmanagerKey]
		_, hasTemplates = fields[userConfigTemplatesKey]
	}
	if !hasConfig && !hasTemplates {
		if docErr != nil {
			return AlertmanagerUserConfig{}, errors.New("failed to parse input")
		}
		if requireWrapper {
			return AlertmanagerUserConfig{}, nil
		}
		// A plain Alertmanager configuration: keep the bytes the user wrote.
		return AlertmanagerUserConfig{AlertmanagerConfig: string(data)}, nil
	}

	// Ignore extra wrapper keys in the struct decode, as Mimir does.
	var cfg AlertmanagerUserConfig
	err := root.Decode(&cfg)
	if duplicateErr := yamlDuplicateKeyError(err); duplicateErr != nil {
		return AlertmanagerUserConfig{}, fmt.Errorf("failed to parse input: %w", duplicateErr)
	}
	var configErr error
	if err != nil && cfg.AlertmanagerConfig == "" && hasConfig {
		// A bad template can stop decoding before alertmanager_config is read.
		var configOnly struct {
			AlertmanagerConfig string `yaml:"alertmanager_config"`
		}
		configErr = root.Decode(&configOnly)
		if configErr == nil {
			cfg.AlertmanagerConfig = configOnly.AlertmanagerConfig
		}
	}
	if cfg.AlertmanagerConfig == "" && (!requireWrapper || configErr != nil) {
		return AlertmanagerUserConfig{}, fmt.Errorf(
			"%s must be a non-empty string that holds the Alertmanager configuration", userConfigAlertmanagerKey)
	}
	if err != nil {
		return AlertmanagerUserConfig{}, fmt.Errorf("%s must map template file names to their contents", userConfigTemplatesKey)
	}
	if docErr != nil {
		return AlertmanagerUserConfig{}, errors.New("failed to parse input")
	}
	return cfg, nil
}

// checkAlertmanagerWrapperKeys checks root keys before a bad value can stop decoding.
func checkAlertmanagerWrapperKeys(mapping *yamlv3.Node) error {
	seen := make(map[string]*yamlv3.Node, 2)
	for i := 0; i < len(mapping.Content); i += 2 {
		key := mapping.Content[i]
		scalar := key
		if key.Kind == yamlv3.AliasNode {
			scalar = key.Alias
		}
		if scalar == nil || scalar.Kind != yamlv3.ScalarNode {
			continue
		}
		field := scalar.Value
		if field != userConfigAlertmanagerKey && field != userConfigTemplatesKey {
			continue
		}
		if first := seen[field]; first != nil {
			var msg string
			if first.Kind == yamlv3.ScalarNode && key.Kind == yamlv3.ScalarNode {
				msg = fmt.Sprintf("line %d: mapping key %q already defined at line %d", key.Line, field, first.Line)
			} else {
				msg = fmt.Sprintf("line %d: field %s already set in type %T", key.Line, field, AlertmanagerUserConfig{})
			}
			return &yamlv3.TypeError{Errors: []string{msg}}
		}
		seen[field] = key
	}
	return nil
}

var yamlDuplicateKeyPattern = regexp.MustCompile(
	`^line [0-9]+: (mapping key "(?:[^"\\]|\\.)*" already defined at line [0-9]+|field (alertmanager_config|template_files) already set in type alert\.AlertmanagerUserConfig)$`,
)

// yamlDuplicateKeyError retains key-only diagnostics without exposing scalar
// excerpts from other type errors in the same decode.
func yamlDuplicateKeyError(err error) error {
	typeErr, ok := errors.AsType[*yamlv3.TypeError](err)
	if !ok {
		return nil
	}
	var duplicates []string
	for _, msg := range typeErr.Errors {
		if yamlDuplicateKeyPattern.MatchString(msg) {
			duplicates = append(duplicates, msg)
		}
	}
	if len(duplicates) == 0 {
		return nil
	}
	return &yamlv3.TypeError{Errors: duplicates}
}

// addTemplateFiles adds the template files at paths to cfg. Each path must be
// a file, not a directory. The base name of each file is its template name.
func addTemplateFiles(cfg *AlertmanagerUserConfig, inputName string, paths []string) error {
	sources := make(map[string]string, len(cfg.TemplateFiles))
	for name := range cfg.TemplateFiles {
		sources[name] = userConfigTemplatesKey + " in " + inputName
	}

	for _, path := range paths {
		info, err := os.Stat(path)
		if err != nil {
			if pathErr, ok := errors.AsType[*fs.PathError](err); ok {
				err = pathErr.Err
			}
			return fmt.Errorf("--template %s: %w", path, err)
		}
		if info.IsDir() {
			return fmt.Errorf("--template %s: is a directory; pass template files (for example %s/*.tmpl)", path, path)
		}

		name := filepath.Base(path)
		if source, ok := sources[name]; ok {
			return fmt.Errorf("template %q from %s is already defined by %s", name, path, source)
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("failed to read template file %s: %w", path, err)
		}
		if cfg.TemplateFiles == nil {
			cfg.TemplateFiles = make(map[string]string)
		}
		cfg.TemplateFiles[name] = string(content)
		sources[name] = path
	}
	return nil
}
