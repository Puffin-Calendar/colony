package main

import "testing"

func TestTheSettingDecidesHowManyTasksRunHere(t *testing.T) {
	t.Setenv("COLONY_DIR", t.TempDir())
	defer func(n int) { slots = n }(slots)
	slots = 2
	if n := places(); n != 2 {
		t.Errorf("without a setting there are %d places, not 2", n)
	}
	if err := settings(func(c *Config) { c.Here = 1000 }); err != nil {
		t.Fatal(err)
	}
	if n := places(); n != 1000 {
		t.Errorf("with the setting there are %d places, not 1000", n)
	}
}
