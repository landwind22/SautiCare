package main

import "testing"

func TestEvalRefusesAutoLanguage(t *testing.T) {
	t.Setenv("SAUTI_ENV", "test")
	if err := runArgs([]string{"-dir", t.TempDir(), "-language", "auto"}); err == nil {
		t.Fatal("auto language accepted")
	}
}

func TestEvalRequiresDir(t *testing.T) {
	t.Setenv("SAUTI_ENV", "test")
	if err := runArgs([]string{"-language", "en"}); err == nil {
		t.Fatal("missing -dir accepted")
	}
}

func TestEvalRefusesUnsetEnvironment(t *testing.T) {
	t.Setenv("SAUTI_ENV", "")
	if err := runArgs([]string{"-dir", t.TempDir(), "-language", "en"}); err == nil {
		t.Fatal("unset SAUTI_ENV accepted")
	}
}

func TestEvalRefusesProduction(t *testing.T) {
	t.Setenv("SAUTI_ENV", "production")
	if err := runArgs([]string{"-dir", t.TempDir(), "-language", "en"}); err == nil {
		t.Fatal("production accepted")
	}
}

func TestEvalSessionRefusesProduction(t *testing.T) {
	t.Setenv("SAUTI_ENV", "production")
	if err := runArgs([]string{"-dir", t.TempDir(), "-language", "en", "-session"}); err == nil {
		t.Fatal("production session accepted")
	}
}
