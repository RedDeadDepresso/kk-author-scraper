package main

import "testing"

// An entry whose name has letters can still be found by a symbol-only alias.
func TestSymbolAliasFindsEntry(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/authors.json"
	if err := saveJSONIndent(path, []AuthorRow{{Name: "Real", Aliases: []string{"●•●", "wssb"}}}); err != nil {
		t.Fatal(err)
	}
	ix, err := loadAuthorsFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if e, _ := ix.find("●•●"); e == nil || e.Name != "Real" {
		t.Fatalf("%+v", e)
	}
}
