package main

import "github.com/spf13/cobra"

func convert() *cobra.Command { return &cobra.Command{Use: "convert", Hidden: true} }
func chain() *cobra.Command   { return &cobra.Command{Use: "chain", Hidden: true} }
