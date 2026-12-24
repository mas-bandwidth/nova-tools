//go:build functional

package contract

func init() {
	publish := func(extra ...string) []string {
		return append([]string{"publish", "example-org/widget", "v1.0.0", "--gate", "file://{dir}/gate/example-org/widget.git",
			"--ledger", "{dir}/ledger.tsv", "--token-env", "GH_TOKEN"}, extra...)
	}
	token := func(e *Env) { e.Set("GH_TOKEN", "not-a-real-token") }
	register(
		Fault{Tool: "release", Name: "publish: a ledger line is malformed",
			Setup: func(e *Env) { token(e); e.Write("ledger.tsv", "not a ledger line\n") }, Argv: publish(),
			Want: Want{Exit: []int{2}, Reason: []string{"line 1 is malformed"}}},
		Fault{Tool: "release", Name: "publish: the token variable is unset", Argv: publish(),
			Want: Want{Exit: []int{2}, Reason: []string{"GH_TOKEN", "not set"}}},
		Fault{Tool: "release", Name: "publish: the gate cannot be read", Setup: token, Argv: publish(),
			Want: Want{Exit: []int{2}, Reason: []string{"reading the gate"}, Remedy: Runs}},
		Fault{Tool: "release", Name: "watch: the state file is corrupt",
			Setup: func(e *Env) { e.Write("state", "garbage\n") },
			Argv:  []string{"watch", "--ledger", "{dir}/ledger.tsv", "--state", "{dir}/state", "--mirrored", "example-org/widget=file://{dir}/gate/example-org/widget.git"},
			Want:  Want{Exit: []int{2}, Reason: []string{"line 1 is malformed", "state file"}}},
		Fault{Tool: "release", Name: "intake: an intake ledger line is malformed",
			Setup: func(e *Env) {
				e.Set("FJ_TOKEN", "x")
				e.Write("intake.tsv", "2026-12-01T00:00:00Z\texample-org/widget\tseven\talice\tabc\n")
			},
			Argv: []string{"intake", "example-org/widget", "7", "--gate", "file://{dir}/gate/example-org/widget.git", "--forgejo", "http://127.0.0.1:9",
				"--forgejo-token-env", "FJ_TOKEN", "--intake-ledger", "{dir}/intake.tsv"},
			Want: Want{Exit: []int{2}, Reason: []string{"line 1 is malformed", "pull request number"}}},
	)
}
