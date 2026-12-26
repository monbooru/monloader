package queue

import (
	"reflect"
	"testing"
	"time"
)

func fill(v reflect.Value) {
	switch v.Kind() {
	case reflect.Struct:
		if v.Type() == reflect.TypeFor[time.Time]() {
			v.Set(reflect.ValueOf(time.Unix(1700000000, 0)))
			return
		}
		for i := range v.NumField() {
			if v.Type().Field(i).IsExported() {
				fill(v.Field(i))
			}
		}
	case reflect.Slice:
		s := reflect.MakeSlice(v.Type(), 1, 1)
		fill(s.Index(0))
		v.Set(s)
	case reflect.String:
		v.SetString("x")
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int64:
		v.SetInt(7)
	}
}

func zeroFields(t *testing.T, where string, v reflect.Value) {
	t.Helper()
	for i := range v.NumField() {
		f := v.Field(i)
		name := where + "." + v.Type().Field(i).Name
		if f.IsZero() {
			t.Errorf("%s is zero after Wire", name)
			continue
		}
		switch f.Kind() {
		case reflect.Struct:
			if f.Type() != reflect.TypeFor[time.Time]() {
				zeroFields(t, name, f)
			}
		case reflect.Slice:
			if f.Index(0).Kind() == reflect.Struct {
				zeroFields(t, name+"[0]", f.Index(0))
			}
		}
	}
}

func TestWireLeavesNoFieldOfAFullJobAtZero(t *testing.T) {
	j := &Job{}
	fill(reflect.ValueOf(&j.jobState).Elem())
	zeroFields(t, "Job", reflect.ValueOf(j.Wire()))
}
