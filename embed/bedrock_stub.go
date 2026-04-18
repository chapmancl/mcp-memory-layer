//go:build !bedrock

package embed

import "fmt"

func newBedrockProvider() (Provider, error) {
	return nil, fmt.Errorf("embed/bedrock: not compiled with bedrock support — rebuild with: go build -tags bedrock")
}
