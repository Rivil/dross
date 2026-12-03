// Package main is the eval fixture: a tiny program the dross eval cases run
// /dross-quick and /dross-execute against.
package main

import "fmt"

// Greet returns the greeting for name.
func Greet(name string) string {
	return "hello, " + name
}

func main() {
	fmt.Println(Greet("world"))
}
