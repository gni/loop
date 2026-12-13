package slash

import (
	"slices"
	"strings"
)

// Filter ranks exact names before prefixes, then offers looser menu matches.
// Dynamic subcommands use canonical names. Preserve the user's alias on insert.
func Filter(query string, extras []Item, dynamic func(cmd, rest string) []Item) ([]Item, string) {
	if !strings.HasPrefix(query, "/") || strings.ContainsAny(query, "\r\n") {
		return nil, ""
	}
	lower := strings.ToLower(query)
	name, rest, sub := strings.Cut(lower, " ")
	var items []Item
	title := "/commands"
	if sub {
		cmd := Builtin(name)
		if cmd == "" {
			return nil, ""
		}
		title = name
		items = builtinSubcommands(cmd)
		if dynamic != nil {
			items = append(items, dynamic(cmd, rest)...)
		}
		if cmd != name {
			for i := range items {
				items[i].Name = name + strings.TrimPrefix(items[i].Name, cmd)
			}
		}
	} else {
		items = Builtins()
		for _, item := range extras {
			if Builtin(strings.ToLower(item.Name)) == "" {
				items = append(items, item)
			}
		}
	}

	var exact, prefix, partial, description []Item
	seen := make(map[string]bool, len(items))
	for _, item := range items {
		key := strings.ToLower(item.Name)
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		switch {
		case key == lower:
			exact = append(exact, item)
		case strings.HasPrefix(key, lower) || (sub && rest == ""):
			prefix = append(prefix, item)
		case sub:
			_, option, _ := strings.Cut(key, " ")
			if !strings.Contains(rest, " ") && strings.Contains(option, rest) {
				partial = append(partial, item)
			}
		case strings.Contains(key, lower[1:]):
			partial = append(partial, item)
		case len(lower) >= 3 && strings.Contains(strings.ToLower(item.Description), lower[1:]):
			description = append(description, item)
		}
	}
	// Keep shortcuts out of the main list. An exact alias must still win
	// over a longer command, e.g. /h before /hotkeys.
	if !sub && len(exact) == 0 {
		if item, ok := byName[name]; ok {
			item.Name = name
			exact = append(exact, item)
		} else if len(prefix) == 0 {
			for alias, item := range byName {
				if strings.HasPrefix(alias, name) {
					item.Name = alias
					prefix = append(prefix, item)
				}
			}
			slices.SortFunc(prefix, func(a, b Item) int { return strings.Compare(a.Name, b.Name) })
		}
	}
	matched := slices.Concat(exact, prefix, partial, description)
	if len(matched) == 0 {
		return nil, ""
	}
	return matched, title
}
