package exportendpoint

import (
	"strings"
	"testing"

	"github.com/cloudogu/ces-exporter/discovery"
	"github.com/stretchr/testify/assert"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/utils/ptr"
)

func TestID(t *testing.T) {
	t.Run("deployment uses kind and name", func(t *testing.T) {
		id := ID(discovery.ResourceRef{Kind: "Deployment", Name: "redmine"}, nil)

		assert.Equal(t, "deployment.redmine", id)
	})

	t.Run("statefulset replica appends ordinal", func(t *testing.T) {
		assert.Equal(t, "statefulset.nexus-postgresql.0", ID(discovery.ResourceRef{Kind: "StatefulSet", Name: "nexus-postgresql"}, ptr.To[int32](0)))
		assert.Equal(t, "statefulset.nexus.3", ID(discovery.ResourceRef{Kind: "StatefulSet", Name: "nexus"}, ptr.To[int32](3)))
	})

	t.Run("id longer than a label value is shortened with a hash", func(t *testing.T) {
		name := strings.Repeat("a", 70)

		id := ID(discovery.ResourceRef{Kind: "Deployment", Name: name}, nil)

		// expected value computed independently with sha256sum over "deployment.<70×a>"
		assert.Equal(t, "deployment.aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa-37f0c96d", id)
		assert.Empty(t, validation.IsValidLabelValue(id))
	})

	t.Run("id of 64 characters is the shortest one to be shortened", func(t *testing.T) {
		name := strings.Repeat("c", 64-len("deployment."))

		id := ID(discovery.ResourceRef{Kind: "Deployment", Name: name}, nil)

		// expected value computed independently with sha256sum over "deployment.<53×c>"
		assert.Equal(t, "deployment.ccccccccccccccccccccccccccccccccccccccccccc-3be98012", id)
		assert.Len(t, id, 63)
	})

	t.Run("id of exactly 63 characters is kept", func(t *testing.T) {
		name := strings.Repeat("b", 63-len("deployment."))

		id := ID(discovery.ResourceRef{Kind: "Deployment", Name: name}, nil)

		assert.Equal(t, "deployment."+name, id)
	})
}

func TestSourcePath(t *testing.T) {
	assert.Equal(t, "/export/nexus-data", SourcePath("nexus-data"))
}

func TestLabelKey(t *testing.T) {
	assert.Equal(t, "k8s.cloudogu.com/exporter-endpoint", LabelKey)
	assert.Empty(t, validation.IsQualifiedName(LabelKey))
}
