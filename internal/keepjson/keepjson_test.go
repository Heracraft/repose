package keepjson

import (
	"encoding/json"
	"reflect"
	"testing"
)

type summary struct {
	ID string `json:"id"`
}

type turn struct {
	ID   string `json:"id,omitempty"`
	Text string `json:"text,omitempty"`
}

type record struct {
	summary
	Turns []turn          `json:"turns"`
	By    map[string]turn `json:"by,omitempty"`
	Last  *turn           `json:"last,omitempty"`
}

func TestAnOlderProgramKeepsWhatANewerOneWrote(t *testing.T) {
	const file = `{"id":"a","goal":{"x":1},
		"turns":[{"id":"1","text":"<q>","cost":5},{"id":"2","z":[1]},{"text":"no id","n":3},{"text":"changes","n":4}],
		"by":{"c":{"id":"k","n":7}},"last":{"id":"2","deep":{"id":"y"}}}`
	var r record
	extra, err := Decode([]byte(file), &r)
	if err != nil || len(r.Turns) != 4 || r.Turns[0].Text != "<q>" {
		t.Fatalf("%v %+v", err, r)
	}
	r.Turns[3].Text = "changed"
	r.Turns = append(r.Turns[1:], turn{ID: "3", Text: "new"}) // the first one deleted
	out, err := Encode(r, extra)
	if err != nil {
		t.Fatal(err)
	}
	var got, want any
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	_ = json.Unmarshal([]byte(`{"id":"a","goal":{"x":1},
		"turns":[{"id":"2","z":[1]},{"text":"no id","n":3},{"text":"changed"},{"id":"3","text":"new"}],
		"by":{"c":{"id":"k","n":7}},"last":{"id":"2","deep":{"id":"y"}}}`), &want)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %s", out)
	}
}

func TestAFileWithNothingUnknown(t *testing.T) {
	var r record
	if extra, err := Decode([]byte(`{"ID":"a","turns":[{"id":"1"}]}`), &r); extra != nil || err != nil || r.ID != "a" {
		t.Errorf("%+v %v %+v", extra, err, r)
	}
	if _, err := Decode([]byte(`{"id":"a"} x`), &r); err == nil {
		t.Error("read a file with more behind it")
	}
}
