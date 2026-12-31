module github.com/nazifbara/feature-flag-platform/sdk

go 1.27.2

require (
	connectrpc.com/connect/v2 v2.0.1
	github.com/nazifbara/feature-flag-platform/evaluator v0.0.0-00010101000000-000000000000
	github.com/nazifbara/feature-flag-platform/gen/go v0.0.0-00010101000000-000000000000
)

require (
	buf.build/gen/go/bufbuild/protovalidate/protocolbuffers/go v1.36.12-20260825204119-511051f7f437.2 // indirect
	google.golang.org/protobuf v1.36.12 // indirect
)

replace github.com/nazifbara/feature-flag-platform/gen/go => ../gen/go

replace github.com/nazifbara/feature-flag-platform/evaluator => ../evaluator
