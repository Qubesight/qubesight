// The offline bundle and the AWS AMI carry the images of the SIGNED release patch (scripts/release/signed-images.sh), not a second build. Static checks of the wiring
// (the real runs need Docker/Packer: scripts/release/test/signed-images.test.sh covers the extract helper with a real patch).
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { describe, it } from 'node:test';
import { MISSING, REPO } from './helpers.mjs';

const SKIP = MISSING('scripts/release/make-offline-bundle.sh', 'scripts/release/signed-images.sh', 'deploy/aws/scripts/build-ami.sh');
const read = (rel) => fs.readFileSync(path.join(REPO, rel), 'utf8');

describe('signed images in the bundle and the AMI', { skip: SKIP }, () => {
  it('the offline bundle needs the signed patch and checks every signed image id', () => {
    const s = read('scripts/release/make-offline-bundle.sh');
    assert.match(s, /\. scripts\/release\/signed-images\.sh/);
    assert.match(s, /qs_signed_patch_path "\$version" "\$arch" "\$patch_file"\)" \|\| die "no signed patch/);
    assert.match(s, /--no-signed-images\) signed=0/); // only an explicit trial option builds from source
    assert.match(s, /signed_id" \] \|\| \[ "\$a_id" = "\$signed_id" \] \|\| die/);
    // the signed branch comes before the build branch, so a signed image is never rebuilt
    assert.ok(s.indexOf('qs_signed_image_file "$signed_dir"') < s.indexOf('elif [ -n "$spec" ]'));
  });

  it('the AMI build extracts the signed patch, uploads it and loads instead of building control-plane, worker and ui', () => {
    const b = read('deploy/aws/scripts/build-ami.sh');
    assert.match(b, /qs_extract_signed_images "\$SIGNED_PATCH"/);
    assert.match(b, /-var "product_images=\$PRODUCT_IMAGES"/);
    const hcl = read('deploy/aws/packer/qubesight-ami.pkr.hcl');
    assert.match(hcl, /variable "product_images"/);
    assert.match(hcl, /destination = "\/tmp\/qs-product-images\.tar"/);
    const i = read('deploy/aws/packer/scripts/02-images.sh');
    assert.match(i, /docker load -i "\$SIGNED\/\$file"/);
    assert.doesNotMatch(i, /^docker compose build 2>&1/m); // no blanket build any more
    assert.match(i, /docker compose build \$build_services/);
    for (const svc of ['control-plane', 'worker', 'ui']) assert.match(i, new RegExp(`for need in [^\\n]*\\b${svc}\\b`));
    assert.match(i, /for svc in control-plane worker ui gateway updater minio/); // everything compose builds is either loaded or built
  });

  it('every compose service that has a build section is handled by the AMI image step', () => {
    const compose = read('docker-compose.yml');
    const built = [...compose.matchAll(/^  ([a-z-]+):\n(?:(?!^  [a-z-]+:\n)[\s\S])*?^    build:/gm)].map((m) => m[1]);
    const i = read('deploy/aws/packer/scripts/02-images.sh');
    const handled = /for svc in ([a-z -]+); do/.exec(i)[1].split(' ');
    for (const s of built) assert.ok(handled.includes(s), `compose builds ${s}, but 02-images.sh neither loads nor builds it`);
  });
});
