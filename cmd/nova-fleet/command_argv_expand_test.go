package main

import (
	"io/fs"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// TestCommandArgvIsNotExpanded: ansible.builtin.command expands environment variables in each argv element by
// default (expand_argument_vars, ansible-core 2.16), so PowerShell's $_ reached powershell.exe as the module's own
// $_, /bin/sh ("The term '/bin/sh.VMCreatorId' is not recognized", the tailscale play's WSL firewall on a real
// machine). Every command task whose argv holds a $ must say expand_argument_vars: false.
func TestCommandArgvIsNotExpanded(t *testing.T) {
	t.Parallel()
	err := fs.WalkDir(embedded, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".yml") || strings.HasPrefix(path, "templates/") {
			return err
		}
		b, err := fs.ReadFile(embedded, path)
		if err != nil {
			return err
		}
		var doc any
		if err := yaml.Unmarshal(b, &doc); err != nil {
			t.Errorf("%s: %v", path, err)
			return nil
		}
		walkCommands(doc, func(task map[string]any, args map[string]any) {
			argv, _ := args["argv"].([]any)
			for _, a := range argv {
				if s, ok := a.(string); ok && strings.Contains(s, "$") {
					if v, ok := args["expand_argument_vars"].(bool); !ok || v {
						t.Errorf("%s: task %q runs an argv with $ but lacks expand_argument_vars: false", path, task["name"])
					}
					return
				}
			}
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func walkCommands(node any, found func(task, args map[string]any)) {
	switch n := node.(type) {
	case []any:
		for _, x := range n {
			walkCommands(x, found)
		}
	case map[string]any:
		for _, key := range []string{"ansible.builtin.command", "command"} {
			if args, ok := n[key].(map[string]any); ok {
				found(n, args)
			}
		}
		for _, v := range n {
			walkCommands(v, found)
		}
	}
}
