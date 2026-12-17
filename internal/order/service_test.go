package order

import (
	"errors"
	"reflect"
	"testing"
)

func TestNormalize(t *testing.T) {
	req := Request{BuyerID: 1, Items: []Item{{"MOUSE", 1}, {"KEYBOARD", 2}, {"MOUSE", 3}}}
	got, err := normalize(req)
	want := []Item{{"KEYBOARD", 2}, {"MOUSE", 4}}
	if err != nil || !reflect.DeepEqual(got.Items, want) {
		t.Fatalf("normalize = %+v, %v; want %+v", got, err, want)
	}
	if len(req.Items) != 3 || req.Items[0].SKUID != "MOUSE" {
		t.Fatal("normalize modified caller items")
	}
}

func TestNormalizeRejectsInvalid(t *testing.T) {
	for _, req := range []Request{
		{BuyerID: 0, Items: []Item{{"MOUSE", 1}}},
		{BuyerID: 1},
		{BuyerID: 1, Items: []Item{{"MOUSE", -1}}},
		{BuyerID: 1, Items: []Item{{"mouse", 1}}},
		{BuyerID: 1, Items: []Item{{"MOUSE", 10000}, {"MOUSE", 1}}},
	} {
		if _, err := normalize(req); !errors.Is(err, ErrInvalidOrder) {
			t.Errorf("normalize(%+v) error = %v", req, err)
		}
	}
}
