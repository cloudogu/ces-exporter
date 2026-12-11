package main

import (
	"fmt"
	"io"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/cloudogu/ces-exporter/discovery"
)

// claimRows returns a header and one row per PVC and workload in inventory
// order. A PVC without discovered workloads still gets a row.
func claimRows(claims []discovery.Claim) [][]string {
	rows := [][]string{{"PVC", "OWNER TYPE", "OWNER", "WORKLOAD", "REPLICAS", "ORDINAL", "PODS"}}
	for _, claim := range claims {
		if len(claim.Workloads) == 0 {
			rows = append(rows, []string{claim.PVCName, string(claim.OwnerType), claim.OwnerName, "-", "-", "-", "-"})
			continue
		}
		for _, use := range claim.Workloads {
			ordinal := "-"
			if use.Ordinal != nil {
				ordinal = strconv.Itoa(int(*use.Ordinal))
			}
			pods := "-"
			if len(use.PodNames) > 0 {
				pods = strings.Join(use.PodNames, ", ")
			}
			rows = append(rows, []string{
				claim.PVCName, string(claim.OwnerType), claim.OwnerName,
				use.Workload.Kind + "/" + use.Workload.Name,
				strconv.Itoa(int(use.DesiredReplicas)), ordinal, pods,
			})
		}
	}
	return rows
}

// podSelectionRows returns one row per selected volume in pod order.
func podSelectionRows(selection discovery.PodSelection) [][]string {
	workload := "-"
	if selection.Workload != nil {
		workload = selection.Workload.Kind + "/" + selection.Workload.Name
	}
	ordinal := "-"
	if selection.Ordinal != nil {
		ordinal = strconv.Itoa(int(*selection.Ordinal))
	}
	rows := [][]string{{"VOLUME", "PVC", "OWNER TYPE", "OWNER", "WORKLOAD", "ORDINAL"}}
	for _, volume := range selection.Volumes {
		rows = append(rows, []string{volume.VolumeName, volume.PVCName, string(volume.OwnerType), volume.OwnerName, workload, ordinal})
	}
	return rows
}

// writeTable writes rows as space-aligned columns. The first row contains the
// headers, and cells contain plain text without tabs or newlines. Write and
// flush errors are returned to the caller.
func writeTable(stdout io.Writer, rows [][]string) error {
	table := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	for _, row := range rows {
		if _, err := fmt.Fprintln(table, strings.Join(row, "\t")); err != nil {
			return err
		}
	}
	return table.Flush()
}
