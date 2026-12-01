package models

import (
	"database/sql/driver"
	"encoding/json"
	"fmt"
)

// JSON is a raw JSON document stored in a text column. An empty document is
// stored as NULL.
type JSON []byte

func (j JSON) Value() (driver.Value, error) {
	if len(j) == 0 {
		return nil, nil
	}
	return string(j), nil
}

func (j *JSON) Scan(value any) error {
	switch v := value.(type) {
	case nil:
		*j = nil
	case []byte:
		*j = append((*j)[:0], v...)
	case string:
		*j = append((*j)[:0], v...)
	default:
		return fmt.Errorf("models: cannot scan %T into JSON", value)
	}
	return nil
}

func (j JSON) MarshalJSON() ([]byte, error) {
	if j == nil {
		return []byte("null"), nil
	}
	return j, nil
}

func (j *JSON) UnmarshalJSON(data []byte) error {
	if j == nil {
		return fmt.Errorf("models: UnmarshalJSON on nil pointer")
	}
	*j = append((*j)[:0], data...)
	return nil
}

// JSONType stores a value of type T as JSON in a text column. The data is
// encoded with encoding/json so rows written by earlier versions stay readable.
type JSONType[T any] struct {
	data T
}

func NewJSONType[T any](data T) JSONType[T] { return JSONType[T]{data: data} }

// Data returns the decoded value.
func (j JSONType[T]) Data() T { return j.data }

func (j JSONType[T]) Value() (driver.Value, error) {
	b, err := json.Marshal(j.data)
	if err != nil {
		return nil, err
	}
	return string(b), nil
}

func (j *JSONType[T]) Scan(value any) error {
	var b []byte
	switch v := value.(type) {
	case nil:
	case []byte:
		b = v
	case string:
		b = []byte(v)
	default:
		return fmt.Errorf("models: cannot scan %T into JSONType", value)
	}
	var data T
	if len(b) > 0 {
		if err := json.Unmarshal(b, &data); err != nil {
			return err
		}
	}
	j.data = data
	return nil
}

func (j JSONType[T]) MarshalJSON() ([]byte, error) { return json.Marshal(j.data) }

func (j *JSONType[T]) UnmarshalJSON(b []byte) error { return json.Unmarshal(b, &j.data) }
