package papi

import (
	"encoding/json"
	"errors"
)

// MigrateGitLabProjectSchema renames only fields referring to the operation's
// top-level arguments. Nested values and numeric constraints retain their meaning.
func MigrateGitLabProjectSchema(raw json.RawMessage) (json.RawMessage, bool, error) {
	if len(raw) == 0 {
		return raw, false, nil
	}
	schema, err := decodeObject(raw)
	if err != nil {
		return nil, false, err
	}
	var hasRepo, hasProject bool
	rename := func(fields map[string]any) {
		value, old := fields["repo"]
		_, current := fields["project"]
		hasRepo = hasRepo || old
		hasProject = hasProject || current
		if old {
			fields["project"] = value
			delete(fields, "repo")
		}
	}
	properties, _ := schema["properties"].(map[string]any)
	rename(properties)
	required, _ := schema["required"].([]any)
	for i, name := range required {
		switch name {
		case "repo":
			hasRepo = true
			required[i] = "project"
		case "project":
			hasProject = true
		}
	}
	enum, _ := schema["enum"].([]any)
	for _, value := range enum {
		object, _ := value.(map[string]any)
		rename(object)
	}
	if !hasRepo {
		return raw, false, nil
	}
	if hasProject {
		return nil, false, errors.New("GitLab grant references both repo and project")
	}
	updated, err := json.Marshal(schema)
	if err != nil {
		return nil, false, err
	}
	if _, err = compileSchema(updated); err != nil {
		return nil, false, err
	}
	return updated, true, nil
}
