package httpapi

import (
	"bytes"
	"encoding/json"
)

// Optional represents a tri-state JSON field: omitted (Set=false), explicit null
// (Set=true, Value=nil), or explicit non-null value (Set=true, Value!=nil).
type Optional[T any] struct {
	Set   bool
	Value *T
}

func (o *Optional[T]) UnmarshalJSON(data []byte) error {
	o.Set = true
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		o.Value = nil
		return nil
	}
	var v T
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	o.Value = &v
	return nil
}
