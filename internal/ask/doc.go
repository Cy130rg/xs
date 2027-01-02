// Package ask asks [Y/n] questions on an interactive terminal. After printing
// the question, it waits half a second and discards unread terminal input and
// bytes already buffered in the reader before reading the answer, so keys
// pressed before the question could be read never count as yes.
//
// This package must never change terminal mode, print extra text, or create
// files.
package ask
