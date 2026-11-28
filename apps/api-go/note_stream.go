package main

import (
	"encoding/json"
	"regexp"
)

var noteStringPattern = regexp.MustCompile(`"(?:overview|title|summary|text|term|definition)"\s*:\s*"((?:\\.|[^"\\])*)"`)

// noteExtractor emits human-readable JSON string values as soon as their
// closing quote arrives. The UI uses them only as a live draft; the final note
// always comes from the fully parsed and validated Summary.
type noteExtractor struct {
	emitted int
}

func (e *noteExtractor) feed(raw string, emit func(string) error) error {
	matches := noteStringPattern.FindAllStringSubmatch(raw, -1)
	for ; e.emitted < len(matches); e.emitted++ {
		var text string
		if err := json.Unmarshal([]byte(`"`+matches[e.emitted][1]+`"`), &text); err != nil {
			continue
		}
		if text == "" {
			continue
		}
		if emit != nil {
			if err := emit(text + "\n"); err != nil {
				return err
			}
		}
	}
	return nil
}
