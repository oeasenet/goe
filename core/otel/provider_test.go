package otel

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCreateResource_CarriesTheConfiguredResourceAttributes(t *testing.T) {
	cfg := newTestConfig()
	cfg.values["OTEL_SERVICE_NAME"] = "orders"
	cfg.values["OTEL_SERVICE_VERSION"] = "2.3.4"
	cfg.values["OTEL_RESOURCE_ATTRIBUTES"] = "deployment.environment=production, cloud.region=us-east-1,service.name=elsewhere"

	res, err := createResource(context.Background(), NewConfig(cfg))
	require.NoError(t, err)

	attrs := map[string]string{}
	for _, kv := range res.Attributes() {
		attrs[string(kv.Key)] = kv.Value.Emit()
	}
	assert.Equal(t, "production", attrs["deployment.environment"])
	assert.Equal(t, "us-east-1", attrs["cloud.region"])
	assert.Equal(t, "orders", attrs["service.name"], "the service name GOE resolved is not replaced")
	assert.Equal(t, "2.3.4", attrs["service.version"])
}
