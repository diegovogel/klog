package session

import (
	"encoding/json"
	"fmt"
	"slices"
)

// data is the sessions.data column: the attributes, and the flash lists of
// Laravel's _flash.new (keys flashed in this request, readable in the next)
// and _flash.old (keys flashed by the previous request, or with now()),
// which ageFlashData moves on at every save.
type data struct {
	Attrs    map[string]json.RawMessage `json:"attrs"`
	FlashNew []string                   `json:"flash_new"`
	FlashOld []string                   `json:"flash_old"`
}

func newData() data { return data{Attrs: map[string]json.RawMessage{}} }

// decodeData reads a stored column. Data that does not decode starts empty,
// as Store::readFromHandler treats a payload that does not unserialize.
func decodeData(s string) data {
	var d data
	if err := json.Unmarshal([]byte(s), &d); err != nil || d.Attrs == nil {
		return newData()
	}
	return d
}

func (d data) encode() (string, error) {
	if d.FlashNew == nil {
		d.FlashNew = []string{}
	}
	if d.FlashOld == nil {
		d.FlashOld = []string{}
	}
	b, err := json.Marshal(d)
	if err != nil {
		return "", fmt.Errorf("session: encoding data: %w", err)
	}
	return string(b), nil
}

// age is Store::ageFlashData: the previous request's flash is forgotten,
// this request's becomes the next request's.
func (d *data) age() {
	for _, k := range d.FlashOld {
		delete(d.Attrs, k)
	}
	d.FlashOld, d.FlashNew = d.FlashNew, nil
}

func (d *data) put(key string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("session: encoding %q: %w", key, err)
	}
	d.Attrs[key] = b
	return nil
}

// addUnique appends the keys not already in list, as array_unique of
// array_merge keeps the first of each.
func addUnique(list []string, keys ...string) []string {
	for _, k := range keys {
		if !slices.Contains(list, k) {
			list = append(list, k)
		}
	}
	return list
}

func remove(list []string, keys ...string) []string {
	return slices.DeleteFunc(slices.Clone(list), func(k string) bool { return slices.Contains(keys, k) })
}
