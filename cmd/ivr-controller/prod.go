package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"go.yaml.in/yaml/v4"
)

type promptCatalogue struct {
	Status string   `yaml:"status"`
	Sounds []string `yaml:"sounds"`
}

func placeholderDial(v string) bool {
	s := strings.ToLower(strings.TrimSpace(v))
	return s == "" || strings.Contains(s, "placeholder") || strings.Contains(s, "pending")
}

// checkProductionVoice refuses a production voice line that cannot ring a
// coordinator, present Sauti's caller ID, dial the trunk, or play recorded
// prompts. Lab and development keep the start-up warnings (UX-7, F-62).
func checkProductionVoice(cataloguePath, soundsDir string) error {
	for _, key := range []string{
		"SAUTI_ARI_DIAL",
		"SAUTI_ARI_CALLER_ID",
		"SAUTI_COORDINATOR_DIAL",
		"SAUTI_COORDINATOR_BACKUP_DIAL",
	} {
		if placeholderDial(os.Getenv(key)) {
			return fmt.Errorf("ivr-controller: production requires a non-placeholder %s", key)
		}
	}
	b, err := os.ReadFile(cataloguePath)
	if err != nil {
		return fmt.Errorf("ivr-controller: production prompt catalogue: %w", err)
	}
	var cat promptCatalogue
	if err := yaml.Unmarshal(b, &cat); err != nil {
		return fmt.Errorf("ivr-controller: production prompt catalogue: %w", err)
	}
	if strings.TrimSpace(cat.Status) != "recorded" {
		return fmt.Errorf("ivr-controller: production requires recorded prompts, catalogue status is %q", cat.Status)
	}
	return checkRecordings(cat.Sounds, soundsDir)
}

// checkRecordings finds a file for every prompt. Asterisk plays silence for a
// missing one, and a caller hears nothing where a question should be.
func checkRecordings(sounds []string, dir string) error {
	if len(sounds) == 0 {
		return errors.New("ivr-controller: the production prompt catalogue lists no sound")
	}
	var missing []string
	for _, id := range sounds {
		// Any format: Asterisk picks the best of name.sln16, name.wav and so on.
		files, err := filepath.Glob(filepath.Join(dir, id) + ".*")
		if err != nil {
			return fmt.Errorf("ivr-controller: recording %s: %w", id, err)
		}
		if !slices.ContainsFunc(files, func(f string) bool {
			fi, err := os.Stat(f)
			return err == nil && fi.Mode().IsRegular() && fi.Size() > 0
		}) {
			missing = append(missing, id)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("ivr-controller: %d of %d recordings are missing or empty under %s, the first is %s", len(missing), len(sounds), dir, missing[0])
	}
	return nil
}
