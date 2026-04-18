//go:build !aws

package mongo

import (
	"context"
	"fmt"
)

// awsCredentials holds credentials fetched from AWS Secrets Manager.
type awsCredentials struct {
	Username     string
	Password     string
	MongoURI     string
	VoyageAPIKey string
}

// fetchAWSCredentials is the stub used when the binary is built without -tags aws.
// Returns an error directing the operator to rebuild with the aws tag.
func fetchAWSCredentials(_ context.Context, _ string) (*awsCredentials, error) {
	return nil, fmt.Errorf(
		"mongo/secrets: not compiled with AWS support — rebuild with: go build -tags aws",
	)
}
