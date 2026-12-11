package config

import (
	"flag"
	"testing"
	"time"
)

func TestReflectionDefaults(t *testing.T) {
	c := Default()
	if !c.Reflection || c.ReflectionModel != "gemini-3.8-flash" || c.ReflectionInterval != 3*time.Hour ||
		c.ReflectionCheckInterval != 10*time.Minute || c.ReflectionMinEarlyGap != 30*time.Minute ||
		c.ReflectionMaxMemoryWrites != 3 || c.ReflectionPromptKey != "reflection-system-prompt" {
		t.Fatalf("reflection defaults = %+v", c)
	}
	if c.ReflectionIssueActions || c.ReflectionRules || c.ReflectionDryRun {
		t.Fatal("optional reflection actions must default to off")
	}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestReflectionFlagsValidate(t *testing.T) {
	for _, args := range [][]string{
		{"--reflection-max-memory-writes=4"},
		{"--reflection-max-memory-writes=0"},
		{"--reflection-interval=0s"},
		{"--reflection-predictions=crystal-ball"},
		{"--reflection-prompt-key="},
	} {
		c := Default()
		fs := flag.NewFlagSet("t", flag.ContinueOnError)
		c.AddFlags(fs)
		if err := fs.Parse(args); err != nil {
			t.Fatal(err)
		}
		if err := c.Validate(); err == nil {
			t.Fatalf("%v: expected validation error", args)
		}
	}
	c := Default()
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	c.AddFlags(fs)
	if err := fs.Parse([]string{"--reflection=false", "--reflection-issue-actions", "--reflection-rules", "--reflection-prompt-qn=session//notes::p"}); err != nil {
		t.Fatal(err)
	}
	if err := c.Validate(); err != nil || c.Reflection || !c.ReflectionIssueActions || !c.ReflectionRules {
		t.Fatalf("parsed = %+v, %v", c, err)
	}
}
