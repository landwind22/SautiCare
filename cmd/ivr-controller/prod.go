package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"go.yaml.in/yaml/v4"

	"sautihealth.com/sauti/internal/platform/ivr"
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
func checkProductionVoice(freeNumber, cataloguePath, soundsDir string) error {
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
	// The texts say that a call comes from this number. One from another number
	// looks like a stranger's, and people do not answer (F-34).
	if shown := os.Getenv("SAUTI_ARI_CALLER_ID"); national(shown) != national(freeNumber) {
		return errors.New("ivr-controller: production: SAUTI_ARI_CALLER_ID is not the free_number of config/front-door.yaml, which every text names")
	}
	cat, err := readCatalogue(cataloguePath)
	if err != nil {
		return err
	}
	if strings.TrimSpace(cat.Status) != "recorded" {
		return fmt.Errorf("ivr-controller: production requires recorded prompts, catalogue status is %q", cat.Status)
	}
	if err := checkRecordings(cat.Sounds, soundsDir); err != nil {
		return err
	}
	// Asterisk's packages put their own sounds under a language.
	if checkRecordings([]string{ivr.GroupPause}, soundsDir) != nil && checkRecordings([]string{"en/" + ivr.GroupPause}, soundsDir) != nil {
		return fmt.Errorf("ivr-controller: %s is missing under %s: install Asterisk's core sounds", ivr.GroupPause, soundsDir)
	}
	return nil
}

func readCatalogue(path string) (cat promptCatalogue, err error) {
	b, err := os.ReadFile(path)
	if err == nil {
		err = yaml.Unmarshal(b, &cat)
	}
	if err != nil {
		return cat, fmt.Errorf("ivr-controller: prompt catalogue: %w", err)
	}
	return cat, nil
}

// checkCatalogue refuses a catalogue that lacks a recording which the
// configuration and the gazetteer in force can ask for: a new decline reason, a
// new ward. The listener would hear nothing there.
func checkCatalogue(path string, needed []string) error {
	cat, err := readCatalogue(path)
	if err != nil {
		return err
	}
	missing := slices.DeleteFunc(slices.Clone(needed), func(s string) bool { return slices.Contains(cat.Sounds, s) })
	if len(missing) > 0 {
		return fmt.Errorf("ivr-controller: the prompt catalogue lacks %d of the %d recordings that the configuration and the gazetteer need, the first is %s", len(missing), len(needed), missing[0])
	}
	return nil
}

// national is a number's last nine digits: 0800 100 200 and +256800100200 are
// one number.
func national(number string) string {
	digits := strings.Map(func(r rune) rune {
		if r < '0' || r > '9' {
			return -1
		}
		return r
	}, number)
	return digits[max(0, len(digits)-9):]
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
