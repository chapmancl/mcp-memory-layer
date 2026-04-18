package config

import (
	"os"
)

// Settings holds all configuration for one endpoint container instance.
// Each running container is responsible for exactly one endpoint, identified
// by EndpointName (MCP_TOOL_NAME env var), which selects its document from
// the mcp_config.mcp_tools MongoDB collection.
type Settings struct {
	// EndpointName selects the mcp_config.mcp_tools document for this container.
	// Maps to MCP_TOOL_NAME env var. Also used as the URL path prefix:
	//   /{EndpointName}/mcp   — MCP Streamable HTTP endpoint
	//   /{EndpointName}/...   — REST management routes
	EndpointName string

	// IsLocal skips AWS Secrets Manager and reads credentials from env vars.
	IsLocal bool

	// MongoHost is the Atlas cluster hostname (e.g. "cluster0.abc12.mongodb.net").
	// The full URI is assembled as: mongodb+srv://{MongoUsername}:{MongoPassword}@{MongoHost}/
	// Maps to MONGO_URL env var.
	MongoHost string

	// MongoUsername is the Atlas database username. Maps to MONGO_USERNAME env var.
	MongoUsername string

	// MongoPassword is the Atlas database password. Maps to MONGO_PASSWORD env var.
	MongoPassword string

	// MongoCreds is the AWS Secrets Manager secret name for Atlas credentials.
	// Used when IsLocal=false; the secret must contain username, password, and mongoUrl keys.
	MongoCreds string

	// VoyageAPIKey is the VoyageAI API key. In local mode it comes from
	// VOYAGEAI_API_KEY env var. In AWS mode it is populated from Secrets Manager.
	VoyageAPIKey string

	// ServerPort is the HTTP listen port (default "8000").
	ServerPort string

	// AutoCreateIndexes controls whether the service bootstraps collections
	// and indexes from atlas_indexes.json on startup. Defaults to true.
	// Set AUTO_CREATE_INDEXES=false to disable.
	AutoCreateIndexes bool
}

// LoadSettings reads configuration from environment variables.
// All variables are optional and fall back to safe defaults for local development.
func LoadSettings() *Settings {
	s := &Settings{
		EndpointName:      getEnv("MCP_TOOL_NAME", "AirbnbSearch"),
		IsLocal:           getEnv("IS_LOCAL", "true") == "true",
		MongoHost:         getEnv("MONGO_URL", ""),
		MongoUsername:     getEnv("MONGO_USERNAME", ""),
		MongoPassword:     getEnv("MONGO_PASSWORD", ""),
		MongoCreds:        getEnv("MONGO_CREDS", ""),
		VoyageAPIKey:      getEnv("VOYAGEAI_API_KEY", ""),
		ServerPort:        getEnv("SERVER_PORT", "8000"),
		AutoCreateIndexes: getEnv("AUTO_CREATE_INDEXES", "true") == "true",
	}
	return s
}

func getEnv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
