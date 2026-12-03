---
issue: 653
type: task
section: Changed
status: done
breaking: false
title: Operator dependency github.com/google/cel-go 0.26.0 to 0.29.0 (indirect, via k8s.io/apiextensions-apiserver)
components: [operator]
---
## Summary

Dependabot bump in `images/operator`: cel-go 0.29.0, antlr4 4.13.1, x/exp updated. The CRD `x-kubernetes-validations`
rules use no backtick identifiers and no type names as variables (cel-go 0.27/0.28 changes), and the operator
tests with the apiserver CEL validator pass. No behaviour change.
