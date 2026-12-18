<?php

declare(strict_types=1);

namespace Mailkern\Tests\Fakes;

use Mailkern\MailServer\ClientSetup\ProfileSigner;

/**
 * Signs set-up profiles as mk-mail does (a CMS SignedData in DER with the profile inside, work item #728), with
 * PHP's OpenSSL and a throwaway self-signed certificate made here, so the tests never need mk-mail for a signature.
 */
final class OpenSslProfileSigner implements ProfileSigner
{
    public int $signed = 0;

    public function sign(string $profile): ?string
    {
        $key = openssl_pkey_new(['private_key_type' => OPENSSL_KEYTYPE_EC, 'curve_name' => 'prime256v1']);
        $csr = $key === false ? false : openssl_csr_new(['commonName' => 'mail.mailkern.example'], $key, ['digest_alg' => 'sha256']);
        $cert = $csr === false || $key === false ? false : openssl_csr_sign($csr, null, $key, 1, ['digest_alg' => 'sha256']);
        if ($cert === false || $key === false) {
            return null;
        }
        $dir = sys_get_temp_dir();
        $in = (string) tempnam($dir, 'mks');
        $out = (string) tempnam($dir, 'mks');
        try {
            file_put_contents($in, $profile);
            if (!openssl_cms_sign($in, $out, $cert, $key, null, OPENSSL_CMS_BINARY, OPENSSL_ENCODING_DER)) {
                return null;
            }
            $this->signed++;
            return (string) file_get_contents($out);
        } finally {
            @unlink($in);
            @unlink($out);
        }
    }
}
