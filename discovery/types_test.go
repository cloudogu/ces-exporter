package discovery

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestOwnerTypeValid(t *testing.T) {
	assert.True(t, OwnerType("dogu").Valid())
	assert.True(t, OwnerType("component").Valid())
	assert.False(t, OwnerType("helmchart").Valid())
	assert.False(t, OwnerType("").Valid())
}
