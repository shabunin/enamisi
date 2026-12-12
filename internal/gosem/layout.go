package gosem

import (
	"fmt"
	"go/ast"
	"go/types"
)

// layout says how much memory the struct type at h takes, or where in its struct the field at h
// lies, as the compiler lays them out on this platform: a line for the hover. It says nothing
// where that depends on a type parameter.
func (s *Snapshot) layout(h *hit) (note string) {
	sizes := types.SizesFor("gc", s.e.env().ctxt.GOARCH)
	if sizes == nil {
		return ""
	}
	defer func() {
		if recover() != nil {
			note = "" // of code that does not compile, sizes are not to be had
		}
	}()
	switch obj := h.obj.(type) {
	case *types.TypeName:
		t := obj.Type()
		if inst, ok := h.view.Info.Instances[h.ident]; ok && inst.Type != nil {
			t = inst.Type // what it is here, given its types
		}
		st, ok := t.Underlying().(*types.Struct)
		if !ok || !sized(t, 0) {
			return ""
		}
		size, used := sizes.Sizeof(st), int64(0)
		for f := range st.Fields() {
			used += sizes.Sizeof(f.Type())
		}
		if size > used {
			return fmt.Sprintf("// %s, %d of them padding", bytesOf(size), size-used)
		}
		return "// " + bytesOf(size)
	case *types.Var:
		st, at := fieldOwner(h, obj)
		if st == nil || !sized(st, 0) {
			return ""
		}
		var fields []*types.Var
		for f := range st.Fields() {
			fields = append(fields, f)
		}
		return fmt.Sprintf("// at offset %d, %s", sizes.Offsetsof(fields)[at], bytesOf(sizes.Sizeof(obj.Type())))
	}
	return ""
}

func bytesOf(n int64) string {
	if n == 1 {
		return "1 byte"
	}
	return fmt.Sprintf("%d bytes", n)
}

// fieldOwner returns the struct that declares the field at h, and the field's place in it.
func fieldOwner(h *hit, field *types.Var) (*types.Struct, int) {
	if !field.IsField() {
		return nil, 0
	}
	info := h.view.Info
	var owner types.Type
	for _, n := range h.path {
		switch n := n.(type) {
		case *ast.SelectorExpr:
			if sel := info.Selections[n]; n.Sel == h.ident && sel != nil && sel.Kind() == types.FieldVal {
				// Through what it is embedded in, to the struct it is a field of.
				owner = sel.Recv()
				for _, i := range sel.Index()[:len(sel.Index())-1] {
					st := structOf(owner)
					if st == nil {
						return nil, 0
					}
					owner = st.Field(i).Type()
				}
			}
		case *ast.StructType, *ast.CompositeLit:
			owner = info.TypeOf(n.(ast.Expr))
		}
		if owner != nil {
			break
		}
	}
	st := structOf(owner)
	if st == nil {
		return nil, 0
	}
	for i := range st.NumFields() {
		if f := st.Field(i); f == field || f.Pos() == field.Pos() && f.Name() == field.Name() {
			return st, i
		}
	}
	return nil, 0
}

// structOf returns the struct that a type is, or points to.
func structOf(t types.Type) *types.Struct {
	if t == nil {
		return nil
	}
	if p, ok := t.Underlying().(*types.Pointer); ok {
		t = p.Elem()
	}
	st, _ := t.Underlying().(*types.Struct)
	return st
}

// sized reports whether the size of a type is known: it is not if a type parameter is part of
// it, other than behind a pointer.
func sized(t types.Type, depth int) bool {
	if _, param := types.Unalias(t).(*types.TypeParam); param || depth > 40 {
		return false
	}
	switch u := t.Underlying().(type) {
	case *types.Struct:
		for f := range u.Fields() {
			if !sized(f.Type(), depth+1) {
				return false
			}
		}
	case *types.Array:
		return sized(u.Elem(), depth+1)
	case *types.Basic:
		return u.Kind() != types.Invalid
	}
	return true
}
