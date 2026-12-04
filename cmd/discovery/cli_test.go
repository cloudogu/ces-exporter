package main

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/cloudogu/ces-exporter/discovery"
	"github.com/stretchr/testify/require"
)

// TestRunHelp verifies that help works without cluster configuration and that
// a failure to write it reaches the caller.
func TestRunHelp(t *testing.T) {
	var out bytes.Buffer
	require.NoError(t, Run(t.Context(), []string{"--help"}, &out))
	require.Contains(t, out.String(), "Usage: discovery [options]")
	require.Contains(t, out.String(), "-format")

	reader, writer := io.Pipe()
	writeErr := errors.New("help output failed")
	require.NoError(t, reader.CloseWithError(writeErr))
	require.ErrorIs(t, Run(t.Context(), []string{"--help"}, writer), writeErr)
}

// TestParseOptionsFormat verifies the JSON default, supported formats, and
// rejection of unknown formats and the removed prettyprint flag.
func TestParseOptionsFormat(t *testing.T) {
	for _, tc := range []struct {
		flag string
		want string
	}{
		{want: "json"},
		{flag: "--format=json", want: "json"},
		{flag: "--format=yaml", want: "yaml"},
		{flag: "--format=list", want: "list"},
		{flag: "--output=json", want: "json"},
		{flag: "--format=csv"},
		{flag: "--format="},
		{flag: "--prettyprint"},
	} {
		t.Run(tc.flag, func(t *testing.T) {
			var args []string
			if tc.flag != "" {
				args = []string{tc.flag}
			}
			opts, err := parseOptions(args, io.Discard)
			if tc.want == "" {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.want, opts.format)
		})
	}
}

// TestWriteResultPodVolumes verifies that the three formats expose the selected
// volume fields and that a table starts with aligned column headings.
func TestWriteResultPodVolumes(t *testing.T) {
	volumes := []discovery.PodVolume{{
		ClaimKey:   discovery.ClaimKey{OwnerType: discovery.OwnerDogu, OwnerName: "nexus", PVCName: "nexus-data"},
		VolumeName: "data",
	}}
	for _, format := range []string{"json", "yaml", "list"} {
		t.Run(format, func(t *testing.T) {
			var out bytes.Buffer
			require.NoError(t, writeResult(&out, volumes, format, podVolumeRows))
			switch format {
			case "json":
				require.JSONEq(t, `[{"ownerType":"dogu","ownerName":"nexus","pvcName":"nexus-data","volumeName":"data"}]`, out.String())
			case "yaml":
				require.Equal(t, "- ownerName: nexus\n  ownerType: dogu\n  pvcName: nexus-data\n  volumeName: data\n", out.String())
			case "list":
				require.Equal(t, "VOLUME  PVC         OWNER TYPE  OWNER\ndata    nexus-data  dogu        nexus\n", out.String())
			}
		})
	}
}

// TestWriteResultClaimTable verifies the table header and that PVCs with
// multiple workloads or without a workload are all represented.
func TestWriteResultClaimTable(t *testing.T) {
	ordinal := int32(0)
	claims := []discovery.Claim{
		{
			ClaimKey: discovery.ClaimKey{OwnerType: discovery.OwnerDogu, OwnerName: "nexus", PVCName: "nexus-data"},
			Workloads: []discovery.ClaimWorkload{
				{Workload: discovery.ResourceRef{Kind: "StatefulSet", Name: "nexus"}, DesiredReplicas: 1, Ordinal: &ordinal, PodNames: []string{"nexus-0"}},
				{Workload: discovery.ResourceRef{Kind: "Deployment", Name: "migrate"}, DesiredReplicas: 0},
			},
		},
		{ClaimKey: discovery.ClaimKey{OwnerType: discovery.OwnerDogu, OwnerName: "legacy", PVCName: "legacy"}},
	}
	var out bytes.Buffer
	require.NoError(t, writeResult(&out, claims, "list", claimRows))
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	require.Len(t, lines, 4)
	require.Equal(t, []string{"PVC", "OWNER", "TYPE", "OWNER", "WORKLOAD", "REPLICAS", "ORDINAL", "PODS"}, strings.Fields(lines[0]))
	require.Equal(t, []string{"nexus-data", "dogu", "nexus", "StatefulSet/nexus", "1", "0", "nexus-0"}, strings.Fields(lines[1]))
	require.Equal(t, []string{"nexus-data", "dogu", "nexus", "Deployment/migrate", "0", "-", "-"}, strings.Fields(lines[2]))
	require.Equal(t, []string{"legacy", "dogu", "legacy", "-", "-", "-", "-"}, strings.Fields(lines[3]))
}

// TestWriteResultEmpty verifies that empty output is represented as an empty
// sequence in JSON and YAML and as a header-only table in list format.
func TestWriteResultEmpty(t *testing.T) {
	for _, format := range []string{"json", "yaml", "list"} {
		t.Run(format, func(t *testing.T) {
			var out bytes.Buffer
			require.NoError(t, writeResult(&out, nil, format, podVolumeRows))
			if format == "list" {
				require.Equal(t, "VOLUME  PVC  OWNER TYPE  OWNER\n", out.String())
				return
			}
			require.Equal(t, "[]\n", out.String())
		})
	}
}
