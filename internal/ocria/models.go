package ocria

// Weights of ocria-nano 1.5.2, pinned so an update cannot change results unnoticed.
var modelSHA256 = map[string]string{
	"det.onnx":           "d25798f552d3a8f593d569ebfe4abc0b51b4f546e77dc310dbe49148b1efc3a0",
	"rec_cjk.onnx":       "075fc393410aaa706f1230932e83550c20bcb86ef09f6d37711c705befa0997b",
	"rec_latin.onnx":     "98c4d195af6f9926c96ee0d7c87f5d0dea77f9b868ffb5cba79a616fc5483cc8",
	"rec_rtl.onnx":       "ea55848a6f1c75c60a5a6cd4501394bc4679ec8b9fb409f0444ea9e5b0e92fee",
	"rec_world.onnx":     "196a9a0da8a6503ce5ba6cab2eea6338c06b90ed1788393463cfbc677a341143",
	"router.onnx":        "daccb2e3ce3891b7cb95037ada3861e05fd288d7678d2a1e662d9483e04dd361",
	"tablenet.onnx":      "fbf0f88fb977ad42fb9fdcb6610ba3e3fea6f44e0d157faa3c3d6bc46597d1f3",
	"tablenet_axial.bin": "92176b8f924d10f58ff26432d85e756adfb294bd8f073a118a3ed9e198197b7d",
}
