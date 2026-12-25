//go:build !linux

package main

func dropRoot(...string) error { return nil }
