package runtime

import "testing"

// A row can be created with no value the program chooses: every column is the
// serial key or can be left empty, and `Repo.create counters {}` asks for the
// next one. The insert names no column, and the row is stored with the key
// SQLite gives it. A serial key passed in the record is skipped as always.
func TestARowWithNoValueToStoreIsCreated(t *testing.T) {
	openTempDB(t)
	ResetMigrationCache()
	t.Cleanup(ResetMigrationCache)
	counters := VEntity{Table: "counters", Fields: []EntityField{
		{Name: "id", SQLType: "INTEGER", NotNull: true, Serial: true},
		{Name: "note", SQLType: "TEXT"},
	}}
	for i, input := range []VRecord{
		{Fields: map[string]Value{}},
		{Fields: map[string]Value{"id": VInt{V: 7}}, Order: []string{"id"}},
	} {
		eff, err := repoCreate([]Value{counters, input})
		if err != nil {
			t.Fatal(err)
		}
		got, err := eff.(VEffect).Run()
		if err != nil {
			t.Fatalf("create %d: %v", i+1, err)
		}
		row, ok := got.(VRecord)
		if !ok {
			t.Fatalf("create %d gave %T", i+1, got)
		}
		if id, _ := row.Fields["id"].(VInt); id.V != int64(i+1) {
			t.Errorf("create %d: id = %v, want %d", i+1, row.Fields["id"], i+1)
		}
	}
}
