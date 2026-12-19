// Package store holds nil-safe shortcuts for reading trak values that the
// schema guarantees. A missing or unreadable value reads as the zero value.
package store

import (
	"strconv"
	"strings"
	"time"

	trak "github.com/desx/trak/go"
)

// Node is a *trak.View or a *trak.Object.
type Node interface {
	Get(path string) (any, error)
	Text(path string) (string, error)
}

// get resolves a path; a nil object has nothing.
func get(n Node, path string) any {
	if o, ok := n.(*trak.Object); ok && o == nil {
		return nil
	}
	x, err := n.Get(path)
	if err != nil {
		return nil
	}
	return x
}

// Obj resolves a path to an object, or nil.
func Obj(n Node, path string) *trak.Object {
	o, _ := get(n, path).(*trak.Object)
	return o
}

// List resolves a path to a list, or nil.
func List(n Node, path string) *trak.List {
	l, _ := get(n, path).(*trak.List)
	return l
}

// Len returns how many items the list at path holds.
func Len(n Node, path string) int {
	l := List(n, path)
	if l == nil {
		return 0
	}
	return int(l.Len())
}

// Text reads a plain value, or a list's current value or default.
func Text(n Node, path string) string {
	if o, ok := n.(*trak.Object); ok && o == nil {
		return ""
	}
	s, err := n.Text(path)
	if err != nil {
		return ""
	}
	return s
}

// Num reads the same as a whole number.
func Num(n Node, path string) int64 { return ParseNum(Text(n, path)) }

// ParseNum reads a trak num as a whole number.
func ParseNum(s string) int64 {
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		return n
	}
	f, _ := strconv.ParseFloat(s, 64)
	return int64(f)
}

// Last returns the latest item of an object list, or nil.
func Last(n Node, list string) *trak.Object {
	l := List(n, list)
	if l == nil || l.Len() == 0 {
		return nil
	}
	x, err := l.Item(-1)
	if err != nil {
		return nil
	}
	o, _ := x.(*trak.Object)
	return o
}

// Values reads an object's plain values at once; nil gives an empty map.
func Values(o *trak.Object) map[string]string {
	if o == nil {
		return map[string]string{}
	}
	m, err := o.Values()
	if err != nil || m == nil {
		return map[string]string{}
	}
	return m
}

// LastValues reads the latest item of an object list.
func LastValues(n Node, list string) map[string]string { return Values(Last(n, list)) }

// Created returns when the object was written.
func Created(o *trak.Object) time.Time {
	if o == nil {
		return time.Time{}
	}
	a, err := o.Created()
	if err != nil {
		return time.Time{}
	}
	return a.Time
}

// Index returns the item number at the end of a path such as sessions.12.
func Index(path string) int {
	n, err := strconv.Atoi(path[strings.LastIndexByte(path, '.')+1:])
	if err != nil {
		return -1
	}
	return n
}
