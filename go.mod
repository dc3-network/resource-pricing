module github.com/dc3-network/resource-pricing

go 1.26.7

tool (
	github.com/magefile/mage
	google.golang.org/protobuf/cmd/protoc-gen-go
)

require (
	github.com/magefile/mage v1.17.2
	github.com/santhosh-tekuri/jsonschema/v6 v6.0.3
	github.com/smoxy-io/goSDK v1.32.0
	go.yaml.in/yaml/v3 v3.0.6
	golang.org/x/net v0.65.0
	golang.org/x/time v0.16.0
	google.golang.org/protobuf v1.36.12
)

require golang.org/x/text v0.45.0 // indirect
