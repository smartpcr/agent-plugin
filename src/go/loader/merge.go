package loader

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
)

// node is one entry of a flattened tree, for merging. Its options keep the source
// position they were decoded from, so an entry the merge takes from the file still
// reports issues at its place in the file.
type node struct {
	options  EntryOptions
	parentID string
	shape    string
}

// shape is the entry's content without its id and children: what a merge compares.
func shape(options EntryOptions) string {
	copy := options.Clone()
	copy.ID = ""
	copy.Children = nil
	encoded, _ := json.Marshal(copy)
	return string(encoded)
}

// flattenTree indexes a tree by tree id; the slice keeps tree order.
func flattenTree(entries []EntryOptions) (map[string]node, []string) {
	return flattenFrom(entries, "")
}

// flattenFrom is flattenTree for entries whose parent is parentID.
func flattenFrom(entries []EntryOptions, parentID string) (map[string]node, []string) {
	nodes := map[string]node{}
	var order []string
	var visit func(level []EntryOptions, parentID string)
	visit = func(level []EntryOptions, parentID string) {
		for _, options := range level {
			id := compose(parentID, options.ID)
			if _, seen := nodes[id]; !seen {
				nodes[id] = node{options: options, parentID: parentID, shape: shape(options)}
				order = append(order, id)
			}
			if len(options.Children) > 0 {
				visit(options.Children, id)
			}
		}
	}
	visit(entries, parentID)
	return nodes, order
}

// assignStableIDs gives each anonymous entry the id of an entry of previous with the
// same parent and shape that is not taken, or a new id, so an anonymous entry keeps
// its identity across reloads.
func assignStableIDs(entries []EntryOptions, parentID string, previous []EntryOptions) {
	nodes, order := flattenTree(previous)
	taken := map[string]bool{}
	for _, options := range entries {
		if options.ID != "" {
			taken[options.ID] = true
		}
	}
	for i := range entries {
		options := &entries[i]
		if options.ID == "" {
			target := shape(*options)
			for _, id := range order {
				candidate := nodes[id]
				if candidate.parentID == parentID && !taken[candidate.options.ID] && candidate.shape == target {
					options.ID = candidate.options.ID
					break
				}
			}
			if options.ID == "" {
				options.ID = newID()
			}
			taken[options.ID] = true
		}
		if len(options.Children) > 0 {
			assignStableIDs(options.Children, compose(parentID, options.ID), previous)
		}
	}
}

// conflict is one value both the file and the runtime changed differently since the
// last sync; the file's value was kept. Field is the entry field ("name", "config",
// "config.port") or empty when the entry itself was removed on one side and edited
// on the other.
type conflict struct {
	ID    string
	Field string
}

// describe describes the conflict for the log, naming the file it was read from.
func (c conflict) describe(file string) string {
	if c.Field == "" {
		return fmt.Sprintf("entry %q was changed both in %s and at runtime; the file wins", c.ID, file)
	}
	return fmt.Sprintf("field %q of entry %q was changed both in %s and at runtime; the file wins", c.Field, c.ID, file)
}

// merge is a three-way merge per entry field of the file's version (theirs) and the
// runtime's (ours) against the last version synced with the file (base). A field
// changed on one side takes that side, so edits to different fields of one entry
// both survive; a field changed on both sides differently keeps the file's value
// and is reported as one conflict. The keys of an object config are merged the same
// way. An entry removed on one side and edited on the other follows the file.
func merge(base, ours, theirs []EntryOptions) (merged []EntryOptions, conflicts []conflict) {
	b, _ := flattenTree(base)
	o, ourOrder := flattenTree(ours)
	t, theirOrder := flattenTree(theirs)

	ids := append([]string{}, theirOrder...)
	for _, id := range ourOrder {
		if _, ok := t[id]; !ok {
			ids = append(ids, id)
		}
	}

	chosen := map[string]node{}
	for _, id := range ids {
		baseShape, ourShape, theirShape := b[id].shape, o[id].shape, t[id].shape
		var pick node
		var ok bool
		switch {
		case ourShape == baseShape:
			pick, ok = t[id]
		case theirShape == baseShape || ourShape == theirShape:
			pick, ok = o[id]
		case ourShape != "" && theirShape != "":
			pick, ok = t[id], true
			var fields []string
			pick.options, fields = mergeFields(b[id].options, o[id].options, t[id].options)
			for _, field := range fields {
				conflicts = append(conflicts, conflict{ID: id, Field: field})
			}
		default:
			conflicts = append(conflicts, conflict{ID: id})
			pick, ok = t[id]
		}
		if ok {
			chosen[id] = pick
		}
	}

	type built struct {
		options  EntryOptions
		children []*built
	}
	var roots []*built
	index := map[string]*built{}
	for _, id := range ids {
		pick, ok := chosen[id]
		if !ok {
			continue
		}
		item := &built{options: pick.options.withoutChildren()}
		if pick.parentID == "" {
			roots = append(roots, item)
		} else if parent, ok := index[pick.parentID]; ok {
			parent.children = append(parent.children, item)
		} else {
			continue // the enclosing group was removed
		}
		index[id] = item
	}

	var materialise func(items []*built) []EntryOptions
	materialise = func(items []*built) []EntryOptions {
		if len(items) == 0 {
			return nil
		}
		result := make([]EntryOptions, len(items))
		for i, item := range items {
			result[i] = item.options
			result[i].Children = materialise(item.children)
		}
		return result
	}
	merged = materialise(roots)
	if merged == nil {
		merged = []EntryOptions{}
	}
	return merged, conflicts
}

// entryField is one field of an entry as the merge compares and takes it.
type entryField struct {
	name  string
	equal func(a, b EntryOptions) bool
	take  func(to *EntryOptions, from EntryOptions)
}

// entryFields are the fields merged as a whole; config is merged per key.
var entryFields = []entryField{
	{"name", func(a, b EntryOptions) bool { return a.Name == b.Name },
		func(to *EntryOptions, from EntryOptions) { to.Name = from.Name }},
	{"group", func(a, b EntryOptions) bool { return a.Group == b.Group },
		func(to *EntryOptions, from EntryOptions) { to.Group = from.Group }},
	{"mount", func(a, b EntryOptions) bool { return a.Mount == b.Mount },
		func(to *EntryOptions, from EntryOptions) { to.Mount = from.Mount }},
	{"disabled", func(a, b EntryOptions) bool { return a.Disabled == b.Disabled && a.DisabledExpr == b.DisabledExpr },
		func(to *EntryOptions, from EntryOptions) {
			to.Disabled, to.DisabledExpr = from.Disabled, from.DisabledExpr
		}},
	{"inject", func(a, b EntryOptions) bool { return slices.Equal(a.Inject, b.Inject) },
		func(to *EntryOptions, from EntryOptions) { to.Inject = slices.Clone(from.Inject) }},
	{"isolate", func(a, b EntryOptions) bool { return maps.Equal(a.Isolate, b.Isolate) },
		func(to *EntryOptions, from EntryOptions) { to.Isolate = from.Clone().Isolate }},
	{"intercept", func(a, b EntryOptions) bool {
		return maps.EqualFunc(a.Intercept, b.Intercept, func(x, y json.RawMessage) bool { return jsonEqual(x, y) })
	}, func(to *EntryOptions, from EntryOptions) { to.Intercept = from.Clone().Intercept }},
}

// mergeFields merges one entry changed on both sides: it starts from the file's
// version, so the entry keeps its source positions, takes each field only the
// runtime changed, and returns the fields both changed differently.
func mergeFields(base, ours, theirs EntryOptions) (EntryOptions, []string) {
	result := theirs.Clone()
	var conflicts []string
	edited := false
	for _, field := range entryFields {
		ourChange, theirChange := !field.equal(ours, base), !field.equal(theirs, base)
		switch {
		case ourChange && !theirChange:
			field.take(&result, ours)
			edited = true
		case ourChange && !field.equal(ours, theirs):
			conflicts = append(conflicts, field.name)
		}
	}
	config, keys := mergeConfig(base.Config, ours.Config, theirs.Config)
	if !jsonEqual(config, theirs.Config) {
		result.Config = config
		edited = true
	}
	conflicts = append(conflicts, keys...)
	if edited {
		// drops decoding issues that no longer describe the entry
		result = result.Clone()
	}
	return result, conflicts
}

// mergeConfig merges three versions of a config. When all three are objects (or
// absent) each top-level key is merged on its own; otherwise the config is one
// value. It returns the merged config and the paths both sides changed differently.
func mergeConfig(base, ours, theirs json.RawMessage) (json.RawMessage, []string) {
	switch {
	case jsonEqual(ours, base):
		return theirs, nil
	case jsonEqual(theirs, base) || jsonEqual(ours, theirs):
		return slices.Clone(ours), nil
	}
	_, baseValues, baseOK := objectMembers(base)
	ourKeys, ourValues, ourOK := objectMembers(ours)
	theirKeys, theirValues, theirOK := objectMembers(theirs)
	if !baseOK || !ourOK || !theirOK {
		return theirs, []string{"config"}
	}
	keys := slices.Clone(theirKeys)
	for _, key := range ourKeys {
		if _, ok := theirValues[key]; !ok {
			keys = append(keys, key)
		}
	}
	same := func(a, b map[string]json.RawMessage, key string) bool {
		x, inA := a[key]
		y, inB := b[key]
		return inA == inB && (!inA || jsonEqual(x, y))
	}
	var conflicts []string
	var out bytes.Buffer
	out.WriteByte('{')
	for _, key := range keys {
		from := theirValues
		switch {
		case same(ourValues, baseValues, key):
		case same(theirValues, baseValues, key) || same(ourValues, theirValues, key):
			from = ourValues
		default:
			conflicts = append(conflicts, "config."+key)
		}
		value, ok := from[key]
		if !ok {
			continue // removed
		}
		if out.Len() > 1 {
			out.WriteByte(',')
		}
		name, _ := json.Marshal(key)
		out.Write(name)
		out.WriteByte(':')
		out.Write(value)
	}
	out.WriteByte('}')
	return json.RawMessage(out.Bytes()), conflicts
}

// objectMembers decodes a JSON object into its keys in order and their values; an
// absent value is an empty object, and ok is false for anything but an object.
func objectMembers(raw json.RawMessage) (keys []string, values map[string]json.RawMessage, ok bool) {
	values = map[string]json.RawMessage{}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, values, true
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return nil, nil, false
	}
	for decoder.More() {
		token, err := decoder.Token()
		key, isKey := token.(string)
		if err != nil || !isKey {
			return nil, nil, false
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, nil, false
		}
		if _, seen := values[key]; !seen {
			keys = append(keys, key)
		}
		values[key] = value
	}
	return keys, values, true
}

// parse decodes a file's text with codec; the entries keep the positions they were
// read from, and an error (a *ParseError) means it is not an array of entries.
func parse(codec Codec, file, text string) ([]EntryOptions, *Document, error) {
	doc, err := Parse(codec, file, []byte(text))
	if err != nil {
		return nil, nil, err
	}
	normalize(doc.Entries)
	return doc.Entries, doc, nil
}
