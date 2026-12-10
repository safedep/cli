// Package installscript holds the tests of the install scripts at the root of the repository:
// install.sh for macOS and Linux, and install.ps1 for Windows. The tests run each script against a
// fake pkg.safedep.io. Each CLI release carries both scripts, and its checksums.txt names them.
package installscript
