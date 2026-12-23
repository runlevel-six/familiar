// SPDX-License-Identifier: Apache-2.0

package policy

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// ModelClass is a kind of model the owner chooses between ("opus"), and the
// exact versions of it the site offers, oldest first (ADR-0026). Which one
// new work uses is the owner's choice in the front door; the first listed
// until they choose. The first class is the default.
type ModelClass struct {
	Class    string         `json:"class"`
	Versions []ModelVersion `json:"versions"`
}

// ModelVersion is one exact model id, as the gateway prices it.
type ModelVersion struct {
	ID string `json:"id"`
	// About is what the owner should know before switching to it, shown as
	// it is on the card that offers it.
	About string `json:"about,omitempty"`
}

// modelClassPrefix: a grant's resource "model-class:opus" stands for every
// version the document lists for that class, and nothing else: it is
// written out when the document loads, so a decision always names an exact
// model and a version the owner hasn't listed is never granted.
const modelClassPrefix = "model-class:"

var (
	modelClassRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)
	modelIDRe    = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{0,63}$`)
)

func checkModels(ms []ModelClass) (map[string][]string, error) {
	classes, ids := map[string][]string{}, map[string]bool{}
	for _, m := range ms {
		if !modelClassRe.MatchString(m.Class) {
			return nil, fmt.Errorf("models: class %q", m.Class)
		}
		if _, dup := classes[m.Class]; dup {
			return nil, fmt.Errorf("models: class %s listed twice", m.Class)
		}
		if len(m.Versions) == 0 || len(m.Versions) > 16 {
			return nil, fmt.Errorf("models: class %s needs 1-16 versions", m.Class)
		}
		for _, v := range m.Versions {
			switch {
			case !modelIDRe.MatchString(v.ID):
				return nil, fmt.Errorf("models: class %s: version %q", m.Class, v.ID)
			case ids[v.ID]:
				return nil, fmt.Errorf("models: %s listed twice", v.ID)
			case len(v.About) > 600:
				return nil, fmt.Errorf("models: %s: about is over 600 bytes", v.ID)
			}
			ids[v.ID] = true
			classes[m.Class] = append(classes[m.Class], v.ID)
		}
	}
	return classes, nil
}

// expandModelClasses replaces "model-class:<class>" with its exact models.
func expandModelClasses(resources []string, classes map[string][]string) ([]string, error) {
	if !slices.ContainsFunc(resources, func(r string) bool { return strings.HasPrefix(r, modelClassPrefix) }) {
		return resources, nil
	}
	var out []string
	for _, r := range resources {
		class, ok := strings.CutPrefix(r, modelClassPrefix)
		if !ok {
			out = append(out, r)
			continue
		}
		vs, known := classes[class]
		if !known {
			return nil, errors.New(r + ": no such class in models")
		}
		for _, id := range vs {
			out = append(out, "model:"+id)
		}
	}
	return out, nil
}

// Models lists the active document's model classes (nil: it has none, and
// the control plane's own list applies).
func (e *Engine) Models() []ModelClass {
	e.mu.RLock()
	defer e.mu.RUnlock()
	if e.active == nil {
		return nil
	}
	return e.active.doc.Models
}
