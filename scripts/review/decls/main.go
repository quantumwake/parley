// Command decls prints the top-level declarations of one Go file: the first
// line (its doc comment included), the last line and the names, one a line.
// scripts/review/samebody.py uses it.
package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
)

func main() {
	fs := token.NewFileSet()
	f, err := parser.ParseFile(fs, os.Args[1], nil, parser.ParseComments)
	if err != nil {
		panic(err)
	}
	for _, d := range f.Decls {
		start := d.Pos()
		var name string
		switch x := d.(type) {
		case *ast.FuncDecl:
			name = x.Name.Name
			if x.Recv != nil {
				t := x.Recv.List[0].Type
				if s, ok := t.(*ast.StarExpr); ok {
					t = s.X
				}
				name = t.(*ast.Ident).Name + "." + name
			}
			if x.Doc != nil {
				start = x.Doc.Pos()
			}
		case *ast.GenDecl:
			if x.Tok == token.IMPORT {
				continue
			}
			for _, s := range x.Specs {
				switch y := s.(type) {
				case *ast.TypeSpec:
					name += y.Name.Name + ","
				case *ast.ValueSpec:
					for _, n := range y.Names {
						name += n.Name + ","
					}
				}
			}
			if x.Doc != nil {
				start = x.Doc.Pos()
			}
		}
		fmt.Printf("%d\t%d\t%s\n", fs.Position(start).Line, fs.Position(d.End()).Line, name)
	}
}
