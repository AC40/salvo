package gcp

// This file is the price table that Offers and VolumeMonthly use when the
// Cloud Billing Catalog API cannot be read. The catalog is the better source,
// because Google changes prices, and Spot prices change up to once a month.
//
// The numbers are the public list prices of Compute Engine in US dollars,
// without tax, as of 2026-12-13. They were worked out from the price list
// that gcloud-compute.com and the google-cloud-pricing-cost-calculator
// project publish from the same catalog. Against that data the table gives
// the on-demand price of every machine type of these families within 0.2 %
// and the Spot price within 1 %.
//
// How a price is built:
//
//	on demand = (vCPUs x family.core + GB x family.ram) x factor of the region
//	spot      = on demand x Spot share of the family in the region
//
// The base prices per vCPU and per GB are in the families table in offers.go
// and are those of us-central1. Google prices the older families (e2, n2,
// n2d, c2, c2d, t2d) and the newer ones (c3, c3d, c4, n4, t2a and so on)
// with two different factors in some regions, so each region has two factors.

// tableDate is the day of the prices in this file.
const tableDate = "2026-12-13"

// tableBase is the region of the base prices.
const tableBase = "us-central1"

// regionPrices are the prices of one region, relative to tableBase.
type regionPrices struct {
	// older and newer are the factors on the base price for the two
	// generations of families.
	older, newer float64
	// disk is the price of one GB of pd-balanced per month.
	disk float64
	// odd holds the factor of a family that follows neither generation.
	odd map[string]float64
	// spot is the Spot price of a family as a share of its on-demand price.
	spot map[string]float64
}

// Prices that do not depend on the region.
const (
	// tableIPHourly is an external IPv4 address in use by a standard
	// instance, per hour. tableSpotIPHourly is the same for a Spot instance.
	tableIPHourly     = 0.005
	tableSpotIPHourly = 0.0025

	// For a region that the table does not know.
	tableUnknownFactor = 1.2
	tableUnknownDisk   = 0.12
	tableUnknownSpot   = 0.5
)

var regionTable = map[string]regionPrices{
	"africa-south1": {older: 1.100, newer: 1.101, disk: 0.1098,
		spot: map[string]float64{"e2": 0.369, "n2": 0.344, "n2d": 0.498, "c2d": 0.464, "t2d": 0.324, "n4": 0.240, "c4": 0.320, "c4a": 0.451, "c4d": 0.450}},
	"asia-east1": {older: 1.158, newer: 1.158, disk: 0.1,
		spot: map[string]float64{"e2": 0.533, "n2": 0.460, "n2d": 0.461, "c2": 0.218, "c2d": 0.129, "t2d": 0.600, "c3": 0.288, "c3d": 0.392, "n4": 0.380, "c4": 0.600, "c4a": 0.330, "c4d": 0.359}},
	"asia-east2": {older: 1.399, newer: 1.399, disk: 0.11,
		spot: map[string]float64{"e2": 0.314, "n2": 0.253, "n2d": 0.524, "c2": 0.515, "c2d": 0.106, "t2d": 0.506, "c3": 0.118, "n4": 0.090, "c4": 0.322}},
	"asia-northeast1": {older: 1.283, newer: 1.284, disk: 0.13,
		spot: map[string]float64{"e2": 0.600, "n2": 0.302, "n2d": 0.598, "c2": 0.286, "c2d": 0.488, "t2d": 0.237, "c3": 0.364, "n4": 0.595, "c4": 0.598, "c4a": 0.423, "c4d": 0.432}},
	"asia-northeast2": {older: 1.284, newer: 1.284, disk: 0.13,
		spot: map[string]float64{"e2": 0.298, "n2": 0.264, "n2d": 0.200, "c2": 0.423, "c2d": 0.138, "t2d": 0.594, "n4": 0.379, "c4": 0.351}},
	"asia-northeast3": {older: 1.284, newer: 1.284, disk: 0.13,
		spot: map[string]float64{"e2": 0.546, "n2": 0.260, "n2d": 0.257, "c2": 0.156, "c2d": 0.389, "c3": 0.328, "n4": 0.495, "c4": 0.443}},
	"asia-south1": {older: 1.201, newer: 1.040, disk: 0.12, odd: map[string]float64{"n2d": 0.660, "c2d": 0.660, "t2d": 0.660, "n4d": 0.760},
		spot: map[string]float64{"e2": 0.600, "n2": 0.297, "n2d": 0.600, "c2": 0.330, "c2d": 0.346, "t2d": 0.600, "c3": 0.155, "c3d": 0.223, "n4": 0.206, "n4d": 0.501, "c4": 0.330, "c4a": 0.401, "c4d": 0.292}},
	"asia-south2": {older: 1.201, newer: 1.040, disk: 0.12,
		spot: map[string]float64{"e2": 0.539, "n2": 0.099, "n2d": 0.596, "c2": 0.128, "c2d": 0.104, "t2d": 0.600, "c3": 0.091, "n4": 0.275, "n4d": 0.253, "c4": 0.355, "c4a": 0.400}},
	"asia-southeast1": {older: 1.234, newer: 1.234, disk: 0.11,
		spot: map[string]float64{"e2": 0.600, "n2": 0.417, "n2d": 0.246, "c2": 0.600, "c2d": 0.570, "t2d": 0.600, "t2a": 0.355, "c3": 0.583, "c3d": 0.596, "n4": 0.541, "n4a": 0.600, "n4d": 0.541, "c4": 0.504, "c4a": 0.600, "c4d": 0.355}},
	"asia-southeast2": {older: 1.345, newer: 1.345, disk: 0.13,
		spot: map[string]float64{"e2": 0.226, "n2": 0.507, "n2d": 0.406, "t2d": 0.231, "c3": 0.109, "n4": 0.290, "c4": 0.145, "c4a": 0.260}},
	"asia-southeast3": {older: 1.050, newer: 1.050, disk: 0.105,
		spot: map[string]float64{"n4": 0.179, "c4": 0.310}},
	"australia-southeast1": {older: 1.419, newer: 1.250, disk: 0.135,
		spot: map[string]float64{"e2": 0.583, "n2": 0.478, "n2d": 0.599, "c2": 0.480, "c2d": 0.090, "t2d": 0.449, "c3": 0.302, "c3d": 0.109, "n4": 0.460, "c4": 0.320, "c4a": 0.210, "c4d": 0.378}},
	"australia-southeast2": {older: 1.206, newer: 1.300, disk: 0.135, odd: map[string]float64{"c2d": 1.419, "t2d": 1.419},
		spot: map[string]float64{"e2": 0.568, "n2": 0.359, "n2d": 0.218, "c2d": 0.197, "t2d": 0.211, "c3": 0.163, "c3d": 0.599, "n4": 0.369, "c4": 0.337, "c4a": 0.210, "c4d": 0.378}},
	"europe-central2": {older: 1.210, newer: 1.210, disk: 0.13,
		spot: map[string]float64{"e2": 0.507, "n2": 0.376, "n2d": 0.598, "c2d": 0.256, "t2d": 0.598, "n4": 0.558, "c4": 0.240, "c4a": 0.260}},
	"europe-north1": {older: 1.101, newer: 1.101, disk: 0.11,
		spot: map[string]float64{"e2": 0.317, "n2": 0.507, "n2d": 0.574, "c2": 0.590, "t2d": 0.599, "c3": 0.441, "c3d": 0.530, "n4": 0.415, "n4d": 0.576, "c4": 0.262, "c4a": 0.256, "c4d": 0.378}},
	"europe-north2": {older: 1.050, newer: 1.050, disk: 0.1,
		spot: map[string]float64{"e2": 0.280, "c3d": 0.402, "n4": 0.452, "c4": 0.340, "c4a": 0.600}},
	"europe-southwest1": {older: 1.180, newer: 1.180, disk: 0.12,
		spot: map[string]float64{"e2": 0.599, "n2": 0.269, "n2d": 0.600, "c2d": 0.246, "t2d": 0.146, "n4": 0.221, "c4": 0.235, "c4a": 0.489, "c4d": 0.378}},
	"europe-west1": {older: 1.100, newer: 1.101, disk: 0.1,
		spot: map[string]float64{"e2": 0.535, "n2": 0.224, "n2d": 0.600, "c2": 0.542, "c2d": 0.146, "t2d": 0.600, "c3": 0.434, "c3d": 0.294, "n4": 0.130, "n4a": 0.600, "n4d": 0.300, "c4": 0.360, "c4a": 0.466, "c4d": 0.600}},
	"europe-west10": {older: 1.288, newer: 1.180, disk: 0.154,
		spot: map[string]float64{"e2": 0.191, "n2": 0.147, "n2d": 0.411, "t2d": 0.503, "c3": 0.186, "n4": 0.418, "c4": 0.425, "c4d": 0.494}},
	"europe-west12": {older: 1.290, newer: 1.290, disk: 0.12,
		spot: map[string]float64{"e2": 0.296, "n2": 0.175, "n2d": 0.172, "c2d": 0.409, "t2d": 0.213, "n4": 0.418, "c4": 0.151}},
	"europe-west2": {older: 1.288, newer: 1.140, disk: 0.12,
		spot: map[string]float64{"e2": 0.415, "n2": 0.208, "n2d": 0.600, "c2": 0.198, "c2d": 0.379, "t2d": 0.474, "c3": 0.600, "c3d": 0.394, "n4": 0.401, "n4a": 0.600, "n4d": 0.541, "c4": 0.504, "c4a": 0.539, "c4d": 0.413}},
	"europe-west3": {older: 1.288, newer: 1.180, disk: 0.12,
		spot: map[string]float64{"e2": 0.600, "n2": 0.471, "n2d": 0.570, "c2": 0.258, "c2d": 0.285, "t2d": 0.447, "c3": 0.365, "c3d": 0.597, "n4": 0.596, "n4a": 0.600, "n4d": 0.528, "c4": 0.546, "c4a": 0.406, "c4d": 0.597}},
	"europe-west4": {older: 1.101, newer: 1.050, disk: 0.11,
		spot: map[string]float64{"e2": 0.600, "n2": 0.352, "n2d": 0.461, "c2": 0.401, "c2d": 0.397, "t2d": 0.600, "t2a": 0.597, "c3": 0.600, "c3d": 0.600, "n4": 0.207, "n4a": 0.600, "n4d": 0.541, "c4": 0.456, "c4a": 0.146, "c4d": 0.474}},
	"europe-west6": {older: 1.310, newer: 1.310, disk: 0.13,
		spot: map[string]float64{"e2": 0.491, "n2": 0.381, "n2d": 0.440, "c2": 0.300, "t2d": 0.600, "n4": 0.532, "c4": 0.600, "c4a": 0.280}},
	"europe-west8": {older: 1.160, newer: 1.160, disk: 0.116,
		spot: map[string]float64{"e2": 0.517, "n2": 0.137, "n2d": 0.241, "c2d": 0.479, "t2d": 0.184, "c3": 0.099, "n4": 0.184, "c4": 0.290}},
	"europe-west9": {older: 1.160, newer: 1.160, disk: 0.116,
		spot: map[string]float64{"e2": 0.562, "n2": 0.264, "n2d": 0.522, "t2d": 0.600, "c3": 0.204, "n4": 0.374, "c4": 0.125, "c4d": 0.396}},
	"me-central1": {older: 1.215, newer: 1.215, disk: 0.1215,
		spot: map[string]float64{"e2": 0.540, "n2": 0.216, "n2d": 0.319, "t2d": 0.247, "c3": 0.090, "n4": 0.505, "c4": 0.270, "c4a": 0.380}},
	"me-central2": {older: 1.600, newer: 1.600, disk: 0.16,
		spot: map[string]float64{"e2": 0.600, "n2": 0.173, "n2d": 0.183, "c2": 0.090, "c2d": 0.091, "t2d": 0.139, "c3": 0.170, "c3d": 0.177, "n4": 0.172, "n4d": 0.238, "c4": 0.127, "c4a": 0.541, "c4d": 0.379}},
	"me-west1": {older: 1.100, newer: 1.100, disk: 0.11,
		spot: map[string]float64{"e2": 0.561, "n2": 0.541, "n2d": 0.281, "c2": 0.108, "c2d": 0.228, "t2d": 0.462, "c3": 0.100, "c3d": 0.599, "n4": 0.260, "n4d": 0.284, "c4": 0.128, "c4a": 0.400, "c4d": 0.379}},
	"northamerica-northeast1": {older: 1.101, newer: 1.101, disk: 0.11,
		spot: map[string]float64{"e2": 0.355, "n2": 0.476, "n2d": 0.595, "c2": 0.197, "c2d": 0.381, "t2d": 0.437, "c3": 0.233, "n4": 0.185, "c4": 0.224, "c4a": 0.460, "c4d": 0.378}},
	"northamerica-northeast2": {older: 1.101, newer: 1.101, disk: 0.11,
		spot: map[string]float64{"e2": 0.228, "n2": 0.090, "n2d": 0.537, "c2d": 0.236, "t2d": 0.213, "c3": 0.174, "n4": 0.386, "c4": 0.370, "c4a": 0.459, "c4d": 0.378}},
	"northamerica-south1": {older: 1.090, newer: 1.090, disk: 0.109,
		spot: map[string]float64{"e2": 0.308, "c3d": 0.210, "n4": 0.266, "c4": 0.252, "c4a": 0.270}},
	"southamerica-east1": {older: 1.587, newer: 1.588, disk: 0.15,
		spot: map[string]float64{"e2": 0.207, "n2": 0.254, "n2d": 0.295, "c2": 0.182, "c2d": 0.150, "t2d": 0.364, "c3": 0.090, "n4": 0.145, "c4": 0.364, "c4a": 0.380}},
	"southamerica-west1": {older: 1.430, newer: 1.430, disk: 0.143,
		spot: map[string]float64{"e2": 0.580, "n2": 0.268, "n2d": 0.208, "c2": 0.112, "t2d": 0.167, "n4": 0.159, "c4": 0.330, "c4a": 0.397}},
	"us-central1": {older: 1.000, newer: 1.000, disk: 0.1,
		spot: map[string]float64{"e2": 0.600, "n2": 0.600, "n2d": 0.556, "c2": 0.440, "c2d": 0.479, "t2d": 0.600, "t2a": 0.538, "c3": 0.354, "c3d": 0.240, "n4": 0.570, "n4a": 0.325, "n4d": 0.598, "c4": 0.599, "c4a": 0.597, "c4d": 0.442}},
	"us-east1": {older: 1.000, newer: 1.000, disk: 0.1,
		spot: map[string]float64{"e2": 0.600, "n2": 0.600, "n2d": 0.556, "c2": 0.440, "c2d": 0.479, "t2d": 0.600, "c3": 0.354, "c3d": 0.240, "n4": 0.570, "n4a": 0.378, "n4d": 0.227, "c4": 0.599, "c4a": 0.597, "c4d": 0.442}},
	"us-east4": {older: 1.126, newer: 1.000, disk: 0.11,
		spot: map[string]float64{"e2": 0.597, "n2": 0.273, "n2d": 0.600, "c2": 0.545, "c2d": 0.331, "t2d": 0.562, "c3": 0.227, "c3d": 0.470, "n4": 0.584, "n4a": 0.600, "n4d": 0.542, "c4": 0.597, "c4a": 0.600, "c4d": 0.554}},
	"us-east5": {older: 1.000, newer: 1.000, disk: 0.1, odd: map[string]float64{"c3d": 1.126},
		spot: map[string]float64{"e2": 0.502, "n2": 0.542, "n2d": 0.305, "c2": 0.156, "t2d": 0.600, "c3": 0.370, "c3d": 0.332, "n4": 0.318, "n4d": 0.505, "c4": 0.538, "c4a": 0.233, "c4d": 0.395}},
	"us-south1": {older: 1.180, newer: 1.180, disk: 0.12,
		spot: map[string]float64{"e2": 0.363, "n2": 0.186, "n2d": 0.419, "t2d": 0.600, "c3": 0.099, "n4": 0.193, "c4": 0.206, "c4a": 0.348}},
	"us-west1": {older: 1.000, newer: 1.000, disk: 0.1,
		spot: map[string]float64{"e2": 0.600, "n2": 0.600, "n2d": 0.556, "c2": 0.440, "c2d": 0.479, "t2d": 0.600, "c3": 0.354, "c3d": 0.240, "n4": 0.570, "n4a": 0.378, "n4d": 0.238, "c4": 0.599, "c4a": 0.597, "c4d": 0.442}},
	"us-west2": {older: 1.201, newer: 1.202, disk: 0.12,
		spot: map[string]float64{"e2": 0.315, "n2": 0.353, "n2d": 0.600, "c2": 0.276, "c2d": 0.340, "t2d": 0.429, "c3": 0.314, "c3d": 0.280, "n4": 0.595, "c4": 0.298, "c4a": 0.397}},
	"us-west3": {older: 1.201, newer: 1.202, disk: 0.12,
		spot: map[string]float64{"e2": 0.330, "n2": 0.400, "n2d": 0.358, "c2": 0.147, "c2d": 0.090, "t2d": 0.600, "c3": 0.600, "n4": 0.182, "n4a": 0.400, "n4d": 0.598, "c4": 0.340, "c4a": 0.400, "c4d": 0.360}},
	"us-west4": {older: 1.126, newer: 1.126, disk: 0.11,
		spot: map[string]float64{"e2": 0.138, "n2": 0.579, "n2d": 0.309, "c2": 0.285, "c2d": 0.234, "t2d": 0.600, "c3": 0.468, "c3d": 0.211, "n4": 0.358, "n4a": 0.400, "n4d": 0.270, "c4": 0.340, "c4a": 0.455, "c4d": 0.184}},
}
