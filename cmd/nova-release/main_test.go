package main

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestHelpListsEveryVerbAndChangesNothing(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	for _, args := range [][]string{nil, {"help"}, {"-h"}, {"--help"}, {"help", "help"}} {
		assert.Equal(t, 0, r.run(args...), args)
		for _, v := range verbs {
			assert.Contains(t, r.out.String(), "  nova-release "+v.name+" ", args)
		}
		assert.Empty(t, r.err.String())
	}
	for _, v := range verbs {
		for _, args := range [][]string{{"help", v.name}, {v.name, "-h"}, {v.name, "--help"}} {
			assert.Equal(t, 0, r.run(args...), args)
			assert.Contains(t, r.out.String(), "nova-release "+v.name+" ", args)
			assert.Empty(t, r.err.String(), args)
		}
	}
	assert.Empty(t, r.w.fetched)
	assert.Empty(t, r.h.calls)
}

func TestUnknownVerbsAndFlagsAreRefused(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	assert.Equal(t, 2, r.run("pubish"))
	assert.Equal(t, "nova-release: unknown verb pubish; the verbs are publish, baseline, watch, intake, app-create and help; run: nova-release help\n", r.err.String())
	assert.Equal(t, 2, r.run("help", "pubish"))
	assert.Equal(t, "nova-release help: no verb pubish; the verbs are publish, baseline, watch, intake, app-create and help; run: nova-release help\n", r.err.String())
	for _, v := range verbs {
		assert.Equal(t, 2, r.run(v.name, "--force"))
		assert.Equal(t, "nova-release "+v.name+": unknown flag --force for "+v.name+"; run: nova-release "+v.name+" -h\n", r.err.String())
		assert.Empty(t, r.out.String())
	}
	assert.Equal(t, 2, r.run("publish", "--dry-run=maybe"))
	assert.Contains(t, r.err.String(), `--dry-run does not take "maybe": it wants true or false`)
}
