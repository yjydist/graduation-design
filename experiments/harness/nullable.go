package harness

import (
	"strconv"
	"time"
)

// Nullable is a CSV cell with an explicit null marker. Empty numeric and
// timestamp cells are also accepted as missing when reading observations.
type Nullable[T string | bool | int | int64 | time.Time] struct {
	Value T
	Valid bool
}

func Some[T string | bool | int | int64 | time.Time](value T) Nullable[T] {
	return Nullable[T]{Value: value, Valid: true}
}

func FromPointer[T string | bool | int | int64 | time.Time](value *T) Nullable[T] {
	if value == nil {
		return Nullable[T]{}
	}
	return Some(*value)
}

func (cell Nullable[T]) Pointer() *T {
	if !cell.Valid {
		return nil
	}
	return &cell.Value
}

func (cell Nullable[T]) MarshalCSV() ([]byte, error) {
	if !cell.Valid {
		return []byte("null"), nil
	}
	switch value := any(cell.Value).(type) {
	case string:
		return []byte(value), nil
	case bool:
		return strconv.AppendBool(nil, value), nil
	case int:
		return strconv.AppendInt(nil, int64(value), 10), nil
	case int64:
		return strconv.AppendInt(nil, value, 10), nil
	case time.Time:
		if !value.IsZero() {
			return value.UTC().AppendFormat(nil, time.RFC3339Nano), nil
		}
	}
	return []byte("null"), nil
}

func (cell *Nullable[T]) UnmarshalCSV(raw []byte) error {
	value := string(raw)
	*cell = Nullable[T]{}
	if value == "null" {
		return nil
	}
	if pointer, ok := any(&cell.Value).(*string); ok {
		*pointer, cell.Valid = value, true
		return nil
	}
	if value == "" {
		return nil
	}
	var err error
	switch pointer := any(&cell.Value).(type) {
	case *bool:
		*pointer, err = strconv.ParseBool(value)
	case *int:
		*pointer, err = strconv.Atoi(value)
	case *int64:
		*pointer, err = strconv.ParseInt(value, 10, 64)
	case *time.Time:
		*pointer, err = time.Parse(time.RFC3339Nano, value)
	}
	cell.Valid = err == nil
	return err
}
