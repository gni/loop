package slash

import (
	"slices"
	"strings"
	"testing"
)

func TestBuiltinNamesAndAliases(t *testing.T) {
	seen := map[string]string{}
	for _, item := range slices.Concat(builtins, shortcuts) {
		for _, name := range append([]string{item.Name}, item.aliases...) {
			if prev, exists := seen[name]; exists {
				t.Fatalf("%s belongs to both %s and %s", name, prev, item.Name)
			}
			seen[name] = item.Name
			if got := Builtin(name); got != item.Name {
				t.Errorf("Builtin(%q) = %q, want %q", name, got, item.Name)
			}
			items, _ := Filter(name, nil, nil)
			if len(items) == 0 || items[0].Name != name {
				t.Errorf("exact command %s lost to a longer suggestion", name)
			}
		}
	}
}

func TestMenuExcludesHiddenAndDuplicateCommands(t *testing.T) {
	extras := []Item{{Name: "/help"}, {Name: "/H"}, {Name: "/ps"}, {Name: "/build"}, {Name: "/build"}}
	items, _ := Filter("/", extras, nil)
	if len(items) != len(builtins)+1 || items[len(items)-1].Name != "/build" {
		t.Errorf("unexpected menu entries %v", items)
	}
	for _, query := range []string{"build", "/config\n/exit", "/templates"} {
		if items, _ := Filter(query, nil, nil); len(items) != 0 {
			t.Errorf("unexpected suggestions for %q: %v", query, items)
		}
	}
}

func TestSubcommandInsertion(t *testing.T) {
	for _, cmd := range builtins {
		options := builtinSubcommands(cmd.Name)
		if cmd.HasSubs != (len(options) > 0) {
			t.Errorf("inconsistent subcommands for %s", cmd.Name)
		}
		for _, opt := range options {
			name, _, _ := strings.Cut(opt.Name, " ")
			if name != cmd.Name || strings.HasSuffix(opt.AcceptText(), " ") != opt.TakesArgs {
				t.Errorf("invalid subcommand %q under %s", opt.Name, cmd.Name)
			}
		}
	}
}
