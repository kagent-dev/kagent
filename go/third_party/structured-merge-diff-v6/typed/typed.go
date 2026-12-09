// Package typed aliases structured-merge-diff v7 so apply configurations generated against v6 build with client-go 0.38.
package typed

import v7 "sigs.k8s.io/structured-merge-diff/v7/typed"

type (
	Parser        = v7.Parser
	ParseableType = v7.ParseableType
	YAMLObject    = v7.YAMLObject
)

var NewParser = v7.NewParser
