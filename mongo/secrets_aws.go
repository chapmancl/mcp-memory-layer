//go:build aws

package mongo

import (
	"context"
	"encoding/json"
	"fmt"

	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
)

// awsCredentials holds credentials fetched from AWS Secrets Manager.
type awsCredentials struct {
	Username     string
	Password     string
	MongoURI     string
	VoyageAPIKey string
}

// fetchAWSCredentials retrieves MongoDB and API credentials from AWS Secrets Manager.
// The secret value must be a JSON object with the following keys:
//
//	username      — MongoDB Atlas username
//	password      — MongoDB Atlas password
//	uri           — Full mongodb+srv:// connection URI
//	voyageapikey  — VoyageAI API key (optional)
func fetchAWSCredentials(ctx context.Context, secretName string) (*awsCredentials, error) {
	if secretName == "" {
		return nil, fmt.Errorf("mongo/secrets: MONGO_CREDS secret name is not set")
	}

	cfg, err := awsconfig.LoadDefaultConfig(ctx)
	if err != nil {
		return nil, fmt.Errorf("mongo/secrets: load AWS config: %w", err)
	}

	client := secretsmanager.NewFromConfig(cfg)

	out, err := client.GetSecretValue(ctx, &secretsmanager.GetSecretValueInput{
		SecretId: &secretName,
	})
	if err != nil {
		return nil, fmt.Errorf("mongo/secrets: GetSecretValue(%q): %w", secretName, err)
	}

	if out.SecretString == nil {
		return nil, fmt.Errorf("mongo/secrets: secret %q has no SecretString", secretName)
	}

	var secret struct {
		Username     string `json:"username"`
		Password     string `json:"password"`
		URI          string `json:"uri"`
		MongoURL     string `json:"mongoUrl"` // alternative key name
		VoyageAPIKey string `json:"voyageapikey"`
	}
	if err := json.Unmarshal([]byte(*out.SecretString), &secret); err != nil {
		return nil, fmt.Errorf("mongo/secrets: parse secret JSON: %w", err)
	}

	// Support both "uri" and "mongoUrl" as the connection string key.
	uri := secret.URI
	if uri == "" {
		uri = secret.MongoURL
	}
	if uri == "" {
		return nil, fmt.Errorf("mongo/secrets: secret %q missing required field 'uri' or 'mongoUrl'", secretName)
	}

	return &awsCredentials{
		Username:     secret.Username,
		Password:     secret.Password,
		MongoURI:     uri,
		VoyageAPIKey: secret.VoyageAPIKey,
	}, nil
}
