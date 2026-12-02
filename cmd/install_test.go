package cmd

import (
	"log/slog"
	"testing"

	"github.com/google/go-cmp/cmp"
	apiv2 "github.com/metal-stack/api/go/metalstack/api/v2"
	installerv1 "github.com/metal-stack/os-installer/api/v1"
	"google.golang.org/protobuf/testing/protocmp"
)

func TestHammer_legacyNics(t *testing.T) {
	tests := []struct {
		name string
		nics []*apiv2.MachineNic
		want []*installerv1.V1MachineNic
	}{
		{
			name: "convert identifier to mac if possible, omit else",
			nics: []*apiv2.MachineNic{
				{Name: "eth2", Mac: "aa:bb", Neighbors: []*apiv2.NeighborNic{{Name: "swp1", Identifier: new("aa:bb:cc:dd:ee:ff")}}},
				{Name: "eth3", Mac: "aa:bc", Neighbors: []*apiv2.NeighborNic{{Name: "swp2", Identifier: new("Eth1/1")}}},
			},
			want: []*installerv1.V1MachineNic{
				{Name: new("eth2"), Mac: new("aa:bb"), Neighbors: []*installerv1.V1MachineNic{{Name: new("swp1"), Mac: new("aa:bb:cc:dd:ee:ff")}}},
				{Name: new("eth3"), Mac: new("aa:bc"), Neighbors: []*installerv1.V1MachineNic{{Name: new("swp2")}}},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := &hammer{
				log: slog.Default(),
			}
			got := h.legacyNics(tt.nics)
			if diff := cmp.Diff(tt.want, got, protocmp.Transform()); diff != "" {
				t.Errorf("Hammer.onlyNicsWithNeighbors() diff = %s", diff)
			}
		})
	}
}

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
