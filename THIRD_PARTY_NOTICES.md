# Third-party notices and corresponding source

This file supplements the third-party notices in `LICENSE`. The MIT license
for WeKnora's own code does not replace the licenses of third-party components.
Keep this file, `LICENSE`, and the `licenses/` directory with redistributed
backend and desktop packages. `scripts/copy-licenses.sh` adds checksum-verified
source archives at packaging time; they are not stored in this Git repository.
Container distributions include the complete bundle in `/app`;
macOS applications include them in `Contents/Resources`.
Windows installers place them next to the installed executable.

Browser builds publish the WeKnora and bundled dependency notices at
`/assets/weknora-licenses.txt` and `/assets/npm-licenses.md`. The former
includes the corresponding source location for the version of noVNC in the
browser bundle. The standalone widget retains the WeKnora notice in its script.
The DocReader image carries its own [third-party notices](docreader/THIRD_PARTY_NOTICES.md)
and an index of the notices present in its installed Python dependencies.

## go-m1cpu

- Component: `github.com/shoenig/go-m1cpu`, version `v0.1.6`.
- Used by the macOS backend/desktop dependency chain through gopsutil. It is
  absent from Linux backend build dependencies. Its source is included in all
  notice bundles for consistent packaging; this does not imply Linux linkage.
- License: Mozilla Public License 2.0, reproduced in
  [`licenses/go-m1cpu-MPL-2.0.txt`](licenses/go-m1cpu-MPL-2.0.txt).
- Attribution: the go-m1cpu project and its contributors. The complete original
  source and notices are preserved in the accompanying archive.
- Modifications by WeKnora: none.
- Corresponding source, available under MPL-2.0, is included in binary releases
  as `licenses/sources/go-m1cpu-v0.1.6.zip`. Source repository users can obtain it from the
  [Go module proxy](https://proxy.golang.org/github.com/shoenig/go-m1cpu/@v/v0.1.6.zip)
  and [upstream repository](https://github.com/shoenig/go-m1cpu/tree/v0.1.6).

## OpenCC dictionary data

- Files: `internal/textconv/data/TSPhrases.txt` and `TSCharacters.txt`, copied
  unchanged from `github.com/longbridgeapp/opencc` version `v0.3.13`.
- Attribution: the OpenCC and longbridge/opencc contributors.
- License: Apache-2.0, reproduced in
  [`licenses/OpenCC-Apache-2.0.txt`](licenses/OpenCC-Apache-2.0.txt).
- Source: [versioned dictionary directory](https://github.com/longbridgeapp/opencc/tree/v0.3.13/dictionary)
  and the two text files distributed with WeKnora's source.
- Only dictionary data is retained. WeKnora uses its own standard-library lookup
  implementation; the upstream Go converter, `liuzl/da`, and GPL-licensed
  `cedar-go` code are not included.

## Goldmark

- Component: `github.com/yuin/goldmark`, version `v1.8.2`.
- Used to identify GFM tables for Wiki machine-write row preservation.
- License: MIT, reproduced in [`licenses/goldmark-MIT.txt`](licenses/goldmark-MIT.txt).
- Copyright: 2019 Yusuke Inuzuka. Modifications by WeKnora: none.
- Source: [upstream repository](https://github.com/yuin/goldmark/tree/v1.8.2).

## Build-only component

The Windows installer template in `cmd/desktop/build/windows/installer/project.nsi`
is based on Wails v2.12.0's MIT-licensed default template, with local changes to
install this notice/source bundle. Its license and copyright are reproduced in
[`licenses/Wails-MIT.txt`](licenses/Wails-MIT.txt).

`cbindgen` 0.29.4 (MPL-2.0) generates the AnyDoc C ABI header during the Rust
build. Its code/tool executable is not copied into the runtime image or release
packages by the current build recipes. Generating the header does not copy the
tool's implementation into the product. If distributing build environments or
the tool itself, retain its license and provide its corresponding source too.

## Docreader page-preprocessing components (Python)

The docreader image straightens and crops photographed pages before OCR. That
capability adds the Python components below. They are redistributed inside the
docreader container image, which owns its own notice bundle
([`docreader/THIRD_PARTY_NOTICES.md`](docreader/THIRD_PARTY_NOTICES.md)) and
indexes the installed wheels' own notice files at build time. They are not
recorded in `licenses/sources/modules.tsv`, because
`scripts/check-license-bundle.sh` verifies that manifest against `go.mod` and
it lists Go modules only.

The versions named here are the ones `docreader/uv.lock` resolves for the
runtime image (Linux, CPython 3.13); a platform-specific resolution is called
out where it differs.

### RapidOCR

- Component: `rapidocr`, version `3.10.1` (Python package, docreader service).
- Used to detect text lines and score their recognition; the page-cropping
  pipeline derives its angle and crop from that geometry.
- License: Apache License 2.0, reproduced in
  [`licenses/rapidocr-Apache-2.0.txt`](licenses/rapidocr-Apache-2.0.txt).
- Copyright: The RapidOCR Authors.
- Model artifacts: the wheel bundles model weights whose copyright is held
  separately by Baidu and/or the applicable PaddleOCR rights holders. The
  wheel's own model notice records their provenance and redistribution terms
  and is reproduced in
  [`licenses/rapidocr-MODEL_LICENSES.txt`](licenses/rapidocr-MODEL_LICENSES.txt).
- Modifications by WeKnora: none. The integration calls the published API.
- Corresponding source: [PyPI](https://pypi.org/project/rapidocr/3.10.1/) and
  [upstream repository](https://github.com/RapidAI/RapidOCR).

### ONNX Runtime

- Component: `onnxruntime`, version `1.20.1` on Linux x86-64 and Windows, and
  `1.23.2` on Linux arm64 and macOS (Python package, docreader service).
- Used as the inference engine RapidOCR runs its models on.
- License: MIT License, reproduced in
  [`licenses/onnxruntime-MIT.txt`](licenses/onnxruntime-MIT.txt). The wheel
  also carries `ThirdPartyNotices.txt` for the components linked into its
  native library; it stays in the installed wheel and is listed in the image's
  `python-packages.json` index.
- Copyright: Microsoft Corporation.
- Modifications by WeKnora: none.
- Corresponding source: [PyPI](https://pypi.org/project/onnxruntime/1.20.1/) and
  [upstream repository](https://github.com/microsoft/onnxruntime); for the
  arm64/macOS resolution, [1.23.2](https://pypi.org/project/onnxruntime/1.23.2/).

### OpenCV (headless)

- Component: `opencv-python-headless`, version `5.1.0.95` (Python package,
  docreader service).
- Used for geometric image operations: rotation with canvas expansion, line
  intersection, homography and warping.
- License: the package metadata declares Apache 2.0 for the OpenCV binary; the
  wheel ships two notice files and both are reproduced here. The Python
  wrapper itself is MIT-licensed, in
  [`licenses/opencv-python-headless-MIT.txt`](licenses/opencv-python-headless-MIT.txt).
  The OpenCV binary's Apache License 2.0 and the notices of the components
  linked into it are in
  [`licenses/opencv-python-headless-THIRD-PARTY.txt`](licenses/opencv-python-headless-THIRD-PARTY.txt).
- Copyright: The OpenCV Foundation and contributors, plus the per-component
  attributions the third-party notice carries.
- Modifications by WeKnora: none.
- Corresponding source: [PyPI](https://pypi.org/project/opencv-python-headless/5.1.0.95/)
  and [upstream repository](https://github.com/opencv/opencv-python).

### NumPy

- Component: `numpy`, version `2.3.4` (Python package, docreader service).
- Used for array manipulation throughout the page-preprocessing pipeline.
- License: BSD 3-Clause License, reproduced in
  [`licenses/numpy-BSD-3-Clause.txt`](licenses/numpy-BSD-3-Clause.txt). The
  same file also lists the compatibly licensed libraries NumPy bundles.
- Copyright: The NumPy Developers.
- Modifications by WeKnora: none.
- Corresponding source: [PyPI](https://pypi.org/project/numpy/2.3.4/) and
  [upstream repository](https://github.com/numpy/numpy).

### Transitive dependencies of the four above

RapidOCR pulls in `shapely` (BSD-3-Clause), `pyclipper` (MIT), `omegaconf`
(BSD-3-Clause), `pyyaml` (MIT), `colorlog` (MIT) and `tqdm` (MPL-2.0 and MIT);
ONNX Runtime pulls in `coloredlogs`, `flatbuffers`, `packaging` and `sympy`.
Their wheels keep their own notice files in the image and are listed in its
`python-packages.json` index; they are not reproduced here.

## Maintaining this bundle


When upgrading the MPL module, update the version, license, and SHA-256 pin in
`licenses/sources/modules.tsv` together. Archives are unmodified Go module proxy
ZIPs, including their original copyright notices. Verify them with
`go mod download -json` and the module's `go.sum` entry before updating.
`scripts/check-license-bundle.sh` checks the pins and notices without downloading
dependencies. `scripts/copy-licenses.sh DESTINATION` obtains the pinned archives
through Go's configured `GOPROXY` and module cache, verifies their SHA-256 hashes,
and includes them in the destination bundle. Offline packaging requires those
module archives to be present in the Go module cache beforehand. To verify a
packaged source directory, run `scripts/check-license-bundle.sh PATH/TO/licenses/sources`.
To verify an unpacked backend or desktop artifact, run
`scripts/check-license-bundle.sh --bundle PATH/TO/PACKAGE`. Verify browser
artifacts with `node frontend/scripts/check-dist-licenses.mjs PATH/TO/WEB`.
When introducing or updating a distributed dependency, check the license of
the actual version shipped, update the applicable notices and corresponding
source information, and verify the resulting artifact.
