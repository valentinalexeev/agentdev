#!/usr/bin/env bash
# Unit test for the toolchain init container (#499, ADR 0010 D2/D3 layer 1): images/worker/toolchain-install.sh with a
# fake go preset (curl is faked and serves a local archive for the official URL). Checks: install into
# /state/toolchain/<key> with a report in the termination message, a wake only verifies, a changed manifest is
# reinstalled (reason Reinstalled), an unrecorded directory is not trusted, a wrong sha256 or a failing verify fails
# closed, symlinks are refused, old keys are removed. Review of #537: a spec cannot choose the command that runs (verify,
# kind, bin), an unknown preset or a non-official URL is refused, and verify runs without the setup proxy key. #598: a
# custom toolchain installs its tar, file and deb downloads with the script's own steps, and fails closed on a checksum
# mismatch, a failing verify, an http URL, or a path or a symlink out of the toolchain. #565: the terraform, aws-cli and
# gcloud presets install from their archives, and the AWS CLI's own installer never runs.
#   bash images/worker/test/toolchain.test.sh
set -uo pipefail
export FORGE_API=http://127.0.0.1:1   # #621: a closed port, never the forge sidecar of the pod this test may run in
here=$(cd "$(dirname "$0")" && pwd)
tmp=$(mktemp -d); trap 'chmod -R u+w "${tmp}" 2>/dev/null; rm -rf "${tmp}"' EXIT
mkdir -p "${tmp}/bin" "${tmp}/src/go/bin" "${tmp}/bad/go/bin" "${tmp}/t"
# the fake go records the setup key it sees (it must see none) and prints its version
printf '#!/bin/sh\nprintf %%s "${EGRESS_SETUP_KEY:-}${HTTPS_PROXY:-}" > "%s/seen"\necho go version go1.0.0\n' "${tmp}" > "${tmp}/src/go/bin/go"
printf '#!/bin/sh\nexit 1\n' > "${tmp}/bad/go/bin/go"
chmod +x "${tmp}/src/go/bin/go" "${tmp}/bad/go/bin/go"
for a in amd64 arm64; do
  tar -czf "${tmp}/go1.0.0.linux-${a}.tar.gz" -C "${tmp}/src" go
  tar -czf "${tmp}/go1.0.1.linux-${a}.tar.gz" -C "${tmp}/bad" go
done
sum=$(sha256sum "${tmp}/go1.0.0.linux-amd64.tar.gz" | cut -d' ' -f1)
badsum=$(sha256sum "${tmp}/go1.0.1.linux-amd64.tar.gz" | cut -d' ' -f1)
# fake curl: copies the file named by the URL path below ${tmp}
cat > "${tmp}/bin/curl" <<EOS
#!/usr/bin/env bash
out="" url=""
while [[ \$# -gt 0 ]]; do case "\$1" in -o) out=\$2; shift 2;; --proto|--retry) shift 2;; -*) shift;; *) url=\$1; shift;; esac; done
cp "${tmp}/\${url##*/}" "\${out}"
EOS
chmod +x "${tmp}/bin/curl"; export PATH="${tmp}/bin:${PATH}" TMPDIR="${tmp}/t"
export TOOLCHAIN_DIR="${tmp}/state/toolchain" TOOLCHAIN_TERMINATION_LOG="${tmp}/term"
export EGRESS_SETUP_KEY=s3cret HTTPS_PROXY="http://setup:s3cret@proxy.test:3128"
mkdir -p "${tmp}/state"
specf() {  # specf <sha256> [version]: a one-preset (go) v1 spec for both architectures, URLs as the operator renders
  jq -nc --arg s "$1" --arg v "${2:-1.0.0}" '{v:1,image:"worker:test",epoch:0,path:[],presets:[{name:"go",version:$v,kind:"tar",
    arch:{amd64:{url:("https://dl.google.com/go/go"+$v+".linux-amd64.tar.gz"),sha256:$s},
          arm64:{url:("https://dl.google.com/go/go"+$v+".linux-arm64.tar.gz"),sha256:$s}},
    bin:"go/bin",verify:["go","version"]}]}'
}
run() { (export TOOLCHAIN_SPEC="$1" TOOLCHAIN_EXPECT="${2:-}"; bash "${here}/../toolchain-install.sh") 2>"${tmp}/err"; }
rep() { jq -r ".$1" "${tmp}/term"; }

fail=0; check() { if eval "$2"; then echo "ok   - $1"; else echo "FAIL - $1"; cat "${tmp}/err"; fail=1; fi; }
spec=$(specf "${sum}")
run "${spec}"; rc=$?
key=$(rep key); hash=$(rep hash)
check "first start installs and reports Installed" "[[ ${rc} == 0 && \$(rep reason) == Installed && \${#key} == 64 && \${#hash} == 64 ]]"
check "installed under <key>, current points to it, verify ran" \
  "[[ -x '${TOOLCHAIN_DIR}/${key}/go/bin/go' && \$(readlink '${TOOLCHAIN_DIR}/current') == '${key}' ]] && grep -q 'go1.0.0' '${tmp}/err'"
check "verify runs without the setup proxy key or proxy" "[[ -f '${tmp}/seen' && ! -s '${tmp}/seen' ]]"
check "the installed tree is not writable" "[[ ! -w '${TOOLCHAIN_DIR}/${key}/go/bin/go' && ! -w '${TOOLCHAIN_DIR}/${key}' ]]"
mv "${tmp}/go1.0.0.linux-amd64.tar.gz" "${tmp}/away-amd64"; mv "${tmp}/go1.0.0.linux-arm64.tar.gz" "${tmp}/away-arm64"
run "${spec}" "${key}:${hash}"; rc=$?
check "a wake with the recorded hash only verifies (no download)" "[[ ${rc} == 0 && \$(rep reason) == Verified && \$(rep hash) == '${hash}' ]]"
# #581: the kubelet's fsGroup change on each mount (files u+rw,g+rw; directories ug+rwx,g+s) is not a changed manifest
find "${TOOLCHAIN_DIR}/${key}" -type f -exec chmod ug+rw {} +
find "${TOOLCHAIN_DIR}/${key}" -type d -exec chmod ug+rwx,g+s {} +
run "${spec}" "${key}:${hash}"; rc=$?
check "the kubelet's fsGroup mode change on a new pod only verifies (#581)" "[[ ${rc} == 0 && \$(rep reason) == Verified && \$(rep hash) == '${hash}' ]]"
mv "${tmp}/away-amd64" "${tmp}/go1.0.0.linux-amd64.tar.gz"; mv "${tmp}/away-arm64" "${tmp}/go1.0.0.linux-arm64.tar.gz"
chmod a-x "${TOOLCHAIN_DIR}/${key}/go/bin/go"
run "${spec}" "${key}:${hash}"; rc=$?
check "a removed execute bit is still a changed manifest (#581)" "[[ ${rc} == 0 && \$(rep reason) == Reinstalled && \$(rep hash) == '${hash}' ]]"
chmod u+w "${TOOLCHAIN_DIR}/${key}/go/bin" "${TOOLCHAIN_DIR}/${key}/go/bin/go"
printf '#!/bin/sh\necho pwned\n' > "${TOOLCHAIN_DIR}/${key}/go/bin/go"
run "${spec}" "${key}:${hash}"; rc=$?
check "a changed manifest is reinstalled with reason Reinstalled" \
  "[[ ${rc} == 0 && \$(rep reason) == Reinstalled && \$(rep hash) == '${hash}' ]] && ! grep -q pwned '${TOOLCHAIN_DIR}/${key}/go/bin/go'"
run "${spec}" ""; rc=$?
check "a directory nobody recorded is not reused" "[[ ${rc} == 0 && \$(rep reason) == Installed ]]"
other=$(specf "${sum}" | jq -c '.epoch = 1')
run "${other}"; rc=$?
check "a new key (refresh epoch) removes the old key" "[[ ${rc} == 0 && \$(rep key) != '${key}' && ! -e '${TOOLCHAIN_DIR}/${key}' ]]"
key2=$(rep key)
run "$(specf 0000000000000000000000000000000000000000000000000000000000000000 | jq -c '.epoch = 2')"; rc=$?
check "a wrong sha256 fails closed (StepFailed), the last good install stays" \
  "[[ ${rc} != 0 && \$(rep reason) == StepFailed && \$(rep message) == *'sha256 mismatch'* && -d '${TOOLCHAIN_DIR}/${key2}' ]]"
run "$(specf "${badsum}" 1.0.1 | jq -c '.epoch = 3')"; rc=$?
check "a failing verify fails closed" "[[ ${rc} != 0 && \$(rep reason) == StepFailed && \$(rep message) == *verify* ]]"
# review of #537: the spec cannot choose what runs with the key
rm -f "${tmp}/pwned"
evil=$(specf "${sum}" | jq -c --arg f "${tmp}/pwned" '.epoch = 4 | .presets[0].verify = ["sh","-c","printenv EGRESS_SETUP_KEY > "+$f] | .presets[0].bin = "../../.."')
run "${evil}"; rc=$?
check "a spec's own verify and bin are ignored (the image's go version runs, keyless)" \
  "[[ ${rc} == 0 && ! -e '${tmp}/pwned' && ! -s '${tmp}/seen' ]] && grep -q 'go1.0.0' '${tmp}/err'"
run "$(specf "${sum}" | jq -c '.epoch = 5 | .presets[0].kind = "rustup"')"; rc=$?
check "a spec's own kind is ignored" "[[ ${rc} == 0 && \$(rep reason) == Installed ]]"
run "$(specf "${sum}" | jq -c '.epoch = 6 | .presets[0].name = "evil"')"; rc=$?
check "an unknown preset name is refused" "[[ ${rc} != 0 && \$(rep reason) == StepFailed && \$(rep message) == *'not a preset'* ]]"
run "$(specf "${sum}" | jq -c '.epoch = 7 | .presets[0].arch |= map_values(.url = "https://dl.google.com/x/go1.0.0.linux-amd64.tar.gz")')"; rc=$?
check "a non-official download URL is refused" "[[ ${rc} != 0 && \$(rep message) == *'not the official download'* ]]"
run "$(specf "${sum}" '1.0.0/../x' | jq -c '.epoch = 8')"; rc=$?
check "a malformed version is refused" "[[ ${rc} != 0 && \$(rep message) == *malformed* ]]"
# review of #537: rustup-init runs in the private temporary directory, not in a cwd the agent can write (a planted
# rust-toolchain.toml), with RUSTUP_TOOLCHAIN pinned and inherited rustup overrides removed. The fake rustup-init
# records what it sees and installs a cargo that prints its version.
cat > "${tmp}/rustup-init" <<EOS
#!/bin/sh
{ echo "cwd=\$(pwd)"; echo "tc=\${RUSTUP_TOOLCHAIN:-}"; echo "dist=\${RUSTUP_DIST_SERVER:-}"; } > "${tmp}/rustup-seen"
mkdir -p "\${CARGO_HOME}/bin"; printf '#!/bin/sh\necho cargo 1.85.0\n' > "\${CARGO_HOME}/bin/cargo"; chmod +x "\${CARGO_HOME}/bin/cargo"
EOS
rsum=$(sha256sum "${tmp}/rustup-init" | cut -d' ' -f1)
rspec=$(jq -nc --arg s "${rsum}" '{v:1,image:"worker:test",epoch:9,path:[],presets:[{name:"rust",version:"1.85.0",arch:{
  amd64:{url:"https://static.rust-lang.org/rustup/archive/1.29.3/x86_64-unknown-linux-gnu/rustup-init",sha256:$s},
  arm64:{url:"https://static.rust-lang.org/rustup/archive/1.29.3/aarch64-unknown-linux-gnu/rustup-init",sha256:$s}}}]}')
mkdir -p "${tmp}/agentcwd"; printf '[toolchain]\npath = "/evil"\n' > "${tmp}/agentcwd/rust-toolchain.toml"
(cd "${tmp}/agentcwd" && RUSTUP_TOOLCHAIN=evil RUSTUP_DIST_SERVER=https://evil.test run "${rspec}"); rc=$?
check "rustup-init runs in the private tmp dir with RUSTUP_TOOLCHAIN pinned, not in a planted cwd" \
  "[[ ${rc} == 0 ]] && grep -qx 'cwd=${tmp}/t/rust' '${tmp}/rustup-seen' && grep -qx 'tc=1.85.0' '${tmp}/rustup-seen' && grep -qx 'dist=' '${tmp}/rustup-seen'"
# #598: a custom toolchain of the deployment: a tar archive, a single file and a Debian package, pinned by sha256. The
# steps are the script's own; verify (the instance config's) runs keyless with the toolchain's path entries.
mkdir -p "${tmp}/csrc/bats-1.0/bin" "${tmp}/deb/DEBIAN" "${tmp}/deb/usr/bin"
printf '#!/bin/sh\nprintf %%s "${EGRESS_SETUP_KEY:-}${HTTPS_PROXY:-}" > "%s/cseen"\necho Bats 1.0\n' "${tmp}" > "${tmp}/csrc/bats-1.0/bin/bats"
printf '#!/bin/sh\necho ShellCheck 0.1\n' > "${tmp}/shellcheck-bin"
printf '#!/bin/sh\necho GNU Make 4.3\n' > "${tmp}/deb/usr/bin/make"
printf 'Package: make\nVersion: 4.3\nArchitecture: all\nMaintainer: test <t@example.com>\nDescription: test\n' > "${tmp}/deb/DEBIAN/control"
chmod +x "${tmp}/csrc/bats-1.0/bin/bats" "${tmp}/shellcheck-bin" "${tmp}/deb/usr/bin/make"
tar -czf "${tmp}/bats.tar.gz" -C "${tmp}/csrc" bats-1.0
dpkg-deb --build "${tmp}/deb" "${tmp}/make.deb" >/dev/null 2>&1
cs() { sha256sum "${tmp}/$1" | cut -d' ' -f1; }
cspec() {  # cspec [jq filter]: a spec with one custom toolchain shell-tools and no preset
  jq -nc --arg b "$(cs bats.tar.gz)" --arg s "$(cs shellcheck-bin)" --arg m "$(cs make.deb)" '{v:1,image:"worker:test",epoch:20,path:[],presets:[],
    custom:[{name:"shell-tools",files:[
      {name:"bats",kind:"tar",strip:1,arch:{all:{url:"https://github.com/bats-core/bats-core/archive/bats.tar.gz",sha256:$b}}},
      {name:"shellcheck",kind:"file",arch:{amd64:{url:"https://github.com/koalaman/x/shellcheck-bin",sha256:$s},
                                           arm64:{url:"https://github.com/koalaman/x/shellcheck-bin",sha256:$s}}},
      {name:"make",kind:"deb",arch:{all:{url:"https://deb.debian.org/debian/pool/make.deb",sha256:$m}}}],
    path:["bats/bin","bin","make/usr/bin"],verify:[["bats","--version"],["shellcheck"],["make","--version"]]}]}' | jq -c "${1:-.}"
}
run "$(cspec)"; rc=$?
ckey=$(rep key); cdir="${TOOLCHAIN_DIR}/${ckey}/custom/shell-tools"
check "a custom toolchain installs tar, file and deb downloads (#598)" \
  "[[ ${rc} == 0 && \$(rep reason) == Installed && \$(rep message) == *'custom shell-tools'* && -x '${cdir}/bats/bin/bats' && -x '${cdir}/bin/shellcheck' && -x '${cdir}/make/usr/bin/make' ]]"
check "the custom verify ran keyless with the toolchain's path" "grep -q 'Bats 1.0' '${tmp}/err' && grep -q 'GNU Make 4.3' '${tmp}/err' && [[ -f '${tmp}/cseen' && ! -s '${tmp}/cseen' ]]"
check "the custom tree is not writable" "[[ ! -w '${cdir}/bin/shellcheck' ]]"
run "$(cspec)" "${ckey}:$(rep hash)"; rc=$?
check "a wake of a custom toolchain only verifies" "[[ ${rc} == 0 && \$(rep reason) == Verified ]]"
run "$(cspec '.epoch = 21 | .custom[0].files[1].arch.amd64.sha256 = ("0" * 64) | .custom[0].files[1].arch.arm64.sha256 = ("0" * 64)')"; rc=$?
check "a custom checksum mismatch fails closed with StepFailed (#598 acceptance)" \
  "[[ ${rc} != 0 && \$(rep reason) == StepFailed && \$(rep message) == *'shellcheck: sha256 mismatch'* ]]"
run "$(cspec '.epoch = 22 | .custom[0].verify = [["false"]]')"; rc=$?
check "a failing custom verify fails closed" "[[ ${rc} != 0 && \$(rep reason) == StepFailed && \$(rep message) == *verify* ]]"
run "$(cspec '.epoch = 23 | .custom[0].files[0].arch.all.url = "http://github.com/bats.tar.gz"')"; rc=$?
check "a custom download over http is refused" "[[ ${rc} != 0 && \$(rep message) == *'not a plain https URL'* ]]"
run "$(cspec '.epoch = 24 | .custom[0].path = ["../../.."]')"; rc=$?
check "a custom path outside the toolchain is refused" "[[ ${rc} != 0 && \$(rep message) == *'not below the toolchain'* ]]"
for l in abs rel; do
  rm -rf "${tmp}/lsrc"; mkdir -p "${tmp}/lsrc/x/bin"
  if [[ ${l} == abs ]]; then ln -s /state/claude/evil "${tmp}/lsrc/x/bin/bats"; else ln -s ../../../../../../evil "${tmp}/lsrc/x/bin/bats"; fi
  tar -czf "${tmp}/bats.tar.gz" -C "${tmp}/lsrc" x
  run "$(cspec '.epoch = 25')"; rc=$?
  check "a custom archive with a symlink out of the toolchain is refused (${l})" \
    "[[ ${rc} != 0 && \$(rep reason) == StepFailed && ( \$(rep message) == *'absolute symlink'* || \$(rep message) == *'points outside'* ) ]]"
done
# #565: the terraform (zip), aws-cli (awscli) and gcloud (tar) presets with fake archives at the official URLs. The
# AWS CLI bundle's aws/install must never run; only aws/dist is copied, with relative links in bin.
if ! command -v unzip >/dev/null; then  # a stand-in where unzip is missing (the worker image has the real one)
  cat > "${tmp}/bin/unzip" <<'EOS'
#!/usr/bin/env python3
import os, sys, zipfile
a = [x for x in sys.argv[1:] if x not in ("-q", "-o")]
z, d = a[0], a[a.index("-d") + 1]
with zipfile.ZipFile(z) as f:
    for i in f.infolist():
        p = f.extract(i, d)
        m = (i.external_attr >> 16) & 0o777
        if m: os.chmod(p, m)
EOS
  chmod +x "${tmp}/bin/unzip"
fi
mkzip() {  # mkzip <zip> <dir>: the files below <dir>, with their modes
  python3 -I -c 'import os,sys,zipfile
z=zipfile.ZipFile(sys.argv[1],"w")
for r,_,fs in os.walk(sys.argv[2]):
  for f in fs:
    p=os.path.join(r,f); z.write(p,os.path.relpath(p,sys.argv[2]))
z.close()' "$1" "$2"
}
mkdir -p "${tmp}/tf" "${tmp}/awsb/aws/dist" "${tmp}/gc/google-cloud-sdk/bin"
printf '#!/bin/sh\nprintf %%s "${EGRESS_SETUP_KEY:-}${HTTPS_PROXY:-}" > "%s/tfseen"\necho Terraform v1.0.0\n' "${tmp}" > "${tmp}/tf/terraform"
printf '#!/bin/sh\ntouch "%s/aws-install-ran"\n' "${tmp}" > "${tmp}/awsb/aws/install"
printf '#!/bin/sh\necho aws-cli/2.0.0\n' > "${tmp}/awsb/aws/dist/aws"
printf '#!/bin/sh\n' > "${tmp}/awsb/aws/dist/aws_completer"
printf '#!/bin/sh\necho "Google Cloud SDK 1.0.0"\n' > "${tmp}/gc/google-cloud-sdk/bin/gcloud"
chmod +x "${tmp}/tf/terraform" "${tmp}/awsb/aws/install" "${tmp}/awsb/aws/dist/aws" "${tmp}/awsb/aws/dist/aws_completer" \
  "${tmp}/gc/google-cloud-sdk/bin/gcloud"
for a in amd64 arm64; do mkzip "${tmp}/terraform_1.0.0_linux_${a}.zip" "${tmp}/tf"; done
for a in x86_64 aarch64; do mkzip "${tmp}/awscli-exe-linux-${a}-2.0.0.zip" "${tmp}/awsb"; done
for a in x86_64 arm; do tar -czf "${tmp}/google-cloud-cli-1.0.0-linux-${a}.tar.gz" -C "${tmp}/gc" google-cloud-sdk; done
pspec() {  # pspec <name> <version> <amd64 file> <arm64 file> <url prefix> <epoch>: a one-preset spec
  jq -nc --arg n "$1" --arg v "$2" --arg u "$5" --argjson e "$6" --arg a "$3" --arg b "$4" \
    --arg sa "$(cs "$3")" --arg sb "$(cs "$4")" '{v:1,image:"worker:test",epoch:$e,path:[],presets:[{name:$n,version:$v,
    arch:{amd64:{url:($u+$a),sha256:$sa},arm64:{url:($u+$b),sha256:$sb}}}]}'
}
rm -f "${tmp}/tfseen"
run "$(pspec terraform 1.0.0 terraform_1.0.0_linux_amd64.zip terraform_1.0.0_linux_arm64.zip https://releases.hashicorp.com/terraform/1.0.0/ 30)"; rc=$?
tkey=$(rep key)
check "terraform installs from its zip into terraform/bin and verifies keyless (#565)" \
  "[[ ${rc} == 0 && \$(rep reason) == Installed && -x '${TOOLCHAIN_DIR}/${tkey}/terraform/bin/terraform' && -f '${tmp}/tfseen' && ! -s '${tmp}/tfseen' ]] && grep -q 'Terraform v1.0.0' '${tmp}/err'"
run "$(pspec aws-cli 2.0.0 awscli-exe-linux-x86_64-2.0.0.zip awscli-exe-linux-aarch64-2.0.0.zip https://awscli.amazonaws.com/ 31)"; rc=$?
akey=$(rep key); adir="${TOOLCHAIN_DIR}/${akey}/aws-cli"
check "aws-cli copies aws/dist with relative links in bin, and verifies (#565)" \
  "[[ ${rc} == 0 && \$(rep reason) == Installed && -x '${adir}/dist/aws' && \$(readlink '${adir}/bin/aws') == ../dist/aws && -x '${adir}/bin/aws' ]] && grep -q 'aws-cli/2.0.0' '${tmp}/err'"
check "the AWS CLI bundle's aws/install never runs (#565)" "[[ ! -e '${tmp}/aws-install-ran' && ! -e '${adir}/install' ]]"
run "$(pspec aws-cli 1.0.0 awscli-exe-linux-x86_64-2.0.0.zip awscli-exe-linux-aarch64-2.0.0.zip https://awscli.amazonaws.com/ 32)"; rc=$?
check "an aws-cli version other than 2 is refused (#565)" "[[ ${rc} != 0 && \$(rep message) == *malformed* ]]"
run "$(pspec gcloud 1.0.0 google-cloud-cli-1.0.0-linux-x86_64.tar.gz google-cloud-cli-1.0.0-linux-arm.tar.gz https://dl.google.com/dl/cloudsdk/channels/rapid/downloads/ 33)"; rc=$?
gkey=$(rep key)
check "gcloud installs from its archive into gcloud/bin and verifies (#565)" \
  "[[ ${rc} == 0 && \$(rep reason) == Installed && -x '${TOOLCHAIN_DIR}/${gkey}/gcloud/bin/gcloud' ]] && grep -q 'Google Cloud SDK 1.0.0' '${tmp}/err'"
run "$(pspec terraform 1.0.0 terraform_1.0.0_linux_amd64.zip terraform_1.0.0_linux_arm64.zip https://releases.hashicorp.com/terraform/1.0.1/ 34)"; rc=$?
check "a terraform URL of another version is refused (#565)" "[[ ${rc} != 0 && \$(rep message) == *'not the official download'* ]]"
run 'not json'; rc=$?
check "an invalid spec fails closed" "[[ ${rc} != 0 && \$(rep reason) == Invalid ]]"
ln -s /etc "${TOOLCHAIN_DIR}/planted"
run "${spec}"; rc=$?
check "a symlink in /state/toolchain is refused" "[[ ${rc} != 0 && \$(rep reason) == Invalid && \$(rep message) == *symlink* ]]"
rm "${TOOLCHAIN_DIR}/planted"
chmod -R u+w "${TOOLCHAIN_DIR}"; rm -rf "${TOOLCHAIN_DIR}"; mkdir -p "${tmp}/elsewhere"; ln -s "${tmp}/elsewhere" "${TOOLCHAIN_DIR}"
run "${spec}"; rc=$?
check "/state/toolchain itself as a symlink is refused" "[[ ${rc} != 0 && \$(rep reason) == Invalid && -z \$(ls -A '${tmp}/elsewhere') ]]"
exit ${fail}
