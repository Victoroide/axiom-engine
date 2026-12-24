package domain

import (
	"encoding/json"
	"encoding/json/jsontext"
)

// MarshalSorted encodes v like json.Marshal, but with the fields of every object
// sorted by name, as in the encoding of a map.
func MarshalSorted(v any) ([]byte, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	err = (*jsontext.Value)(&data).Format(jsontext.ReorderRawObjects(true), jsontext.PreserveRawStrings(true))
	return data, err
}
