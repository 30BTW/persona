# Messages reader for Mac

For maintainers packaging the reader, `node.json` supplies the node and configuration sections of the extension manifest. It has no Manager runtime or connector contribution of its own. The host checks the official provider, the owner's choice of one Mac and the computer's handoff capability. Only that node starts the packaged reader, under a lease.

The built-in fallback uses the same dispatcher through `imessageport`. A running package with a live lease takes precedence for both direct `connector.*` and `plugin.node.call` requests. The reader keeps no machine choice or archive checkpoint.

To build the two node executables offline with Go 1.25 or later, run these commands from the repository root. The temporary module uses only the local Go SDK and this extension.

```sh
stage=$(mktemp -d)
mkdir -p "$stage/server/extensions" "$stage/sdk"
cp -R server/extensions/imessage "$stage/server/extensions/"
cp -R sdk/go "$stage/sdk/"
cd "$stage/server/extensions/imessage"
mv standalone.mod go.mod
export GOWORK=off GOPROXY=off GOTOOLCHAIN=local
go test -mod=readonly ./...
mkdir node
for arch in arm64 amd64; do
  GOOS=darwin GOARCH=$arch go build -mod=readonly -o "node/imessage-node-darwin-$arch" ./cmd/imessage-node
done
```
