//go:build wasip1 && orctest

package main

// testHosts lets the end-to-end tests point the plugin at a local fake of
// Layer. Only builds with -tags orctest have it.
var testHosts = []string{"127.0.0.1", "localhost"}
