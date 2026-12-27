package cmd

import (
	"testing"

	"github.com/google/go-cmp/cmp"
	apiv2 "github.com/metal-stack/api/go/metalstack/api/v2"
	"google.golang.org/protobuf/testing/protocmp"
)

func Test_onlyNicsWithNeighbors(t *testing.T) {
	tests := []struct {
		name string
		nics []*apiv2.MachineNic
		want []*apiv2.MachineNic
	}{
		{
			name: "keep only nics with neighbors",
			nics: []*apiv2.MachineNic{
				{
					Name:      "lan0",
					Neighbors: []*apiv2.NeighborNic{{}},
				},
				{
					Name:      "lan1",
					Neighbors: []*apiv2.NeighborNic{{}},
				},
				{
					Name: "lan1",
				},
			},
			want: []*apiv2.MachineNic{
				{
					Name:      "lan0",
					Neighbors: []*apiv2.NeighborNic{{}},
				},
				{
					Name:      "lan1",
					Neighbors: []*apiv2.NeighborNic{{}},
				},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := onlyNicsWithNeighbors(tt.nics)
			if diff := cmp.Diff(tt.want, got, protocmp.Transform()); diff != "" {
				t.Errorf("onlyNicsWithNeighbors() diff = %s", diff)
			}
		})
	}
}
