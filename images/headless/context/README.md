# Build context for optional binaries

The image pipeline (`smith-imagebuild headless`) places `smith-fake-agent`,
`smith-session-init`, `smith-connect` and `smith-git-credential` under `bin/`
in this directory of the build context, taking them prebuilt from
`--helpers-dir` (`bin/linux-amd64` in a source tree, `/usr/lib/smith/image`
from a distribution package). Files left here on disk never enter the context;
only the pipeline's copies do. The Dockerfile installs whichever helpers it
knows are present, so an empty set still produces a usable image for backend
tests.
