package config

import (
	"strings"
	"testing"
)

func env(values map[string]string) func(string) string {
	return func(name string) string { return values[name] }
}

func TestRead(t *testing.T) {
	if _, err := Read(env(nil)); err == nil || !strings.Contains(err.Error(), "GOOGLE_AUDIENCE") {
		t.Errorf("without an audience: %v", err)
	}
	c, err := Read(env(map[string]string{"GOOGLE_AUDIENCE": "a"}))
	if err != nil || c.Address != "127.0.0.1:8080" || c.GoogleAudience != "a" {
		t.Errorf("defaults: %+v, %v", c, err)
	}
	c, err = Read(env(map[string]string{"GOOGLE_AUDIENCE": "a", "LISTEN_ADDR": "0.0.0.0:80"}))
	if err != nil || c.Address != "0.0.0.0:80" {
		t.Errorf("address: %+v, %v", c, err)
	}
}

func TestReadDatabase(t *testing.T) {
	if _, err := ReadDatabase(env(nil)); err == nil {
		t.Error("no database was accepted")
	}
	_, err := ReadDatabase(env(map[string]string{"DATABASE_URL": "postgres://lockin:hunter2@db:port/x"}))
	if err == nil || strings.Contains(err.Error(), "hunter2") {
		t.Errorf("bad URL: %v", err)
	}
	d, err := ReadDatabase(env(map[string]string{"DATABASE_URL": "postgres://lockin@db:5433/x", "DATABASE_CA_CERT": "ca"}))
	if err != nil || d.Pool.ConnConfig.Host != "db" || d.Pool.ConnConfig.Port != 5433 || d.CA != "ca" {
		t.Errorf("got %+v, %v", d, err)
	}
}
