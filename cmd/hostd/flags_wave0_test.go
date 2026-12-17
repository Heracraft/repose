package main

import (
	"flag"
	"testing"
)

func TestHostdWave0FlagsParseAndDefaultFromEnv(t *testing.T) {
	t.Setenv("HOSTD_PROVIDER", "aws")
	t.Setenv("HOSTD_REGION", "us-east-1")
	t.Setenv("HOSTD_SKU", "m8i.8xlarge")

	fs := flag.NewFlagSet("hostd", flag.ContinueOnError)
	o := options(fs)
	if err := fs.Parse([]string{"--blob-api", "--park-key-api"}); err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if !o.BlobAPI {
		t.Error("BlobAPI = false, want true")
	}
	if !o.Park.KeyAPI {
		t.Error("Park.KeyAPI = false, want true")
	}
	if o.Provider != "aws" || o.Region != "us-east-1" || o.SKU != "m8i.8xlarge" {
		t.Errorf("env defaults = (%q, %q, %q), want (aws, us-east-1, m8i.8xlarge)", o.Provider, o.Region, o.SKU)
	}

	fs2 := flag.NewFlagSet("hostd", flag.ContinueOnError)
	o2 := options(fs2)
	if err := fs2.Parse([]string{"--provider", "metal", "--region", "iad", "--sku", "epyc"}); err != nil {
		t.Fatalf("Parse override: %v", err)
	}
	if o2.Provider != "metal" || o2.Region != "iad" || o2.SKU != "epyc" {
		t.Errorf("flag overrides = (%q, %q, %q), want (metal, iad, epyc)", o2.Provider, o2.Region, o2.SKU)
	}
}
