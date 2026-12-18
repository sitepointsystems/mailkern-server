<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Ui;

use Mailkern\Auth\SessionAuth;
use Mailkern\Http\Request;
use Mailkern\Http\Response;
use Mailkern\Tenancy\Actor;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\PictureFixtures;
use Mailkern\Users\PictureImage;

/**
 * The profile picture in the admin UI (work item #737): upload with a preview on the profile page, Remove, the
 * picture in the header and the account menu, its authenticated and versioned route, and where it goes when the
 * person or their tenant is erased.
 */
final class ProfilePictureTest extends AppTestCase
{
    use PictureFixtures;

    public function testWithoutAPictureTheInitialsShowAndTheProfileOffersAnUpload(): void
    {
        $session = $this->signIn($this->plainUser());
        $x = $this->dom($this->browser($session, 'GET', '/profile'));
        self::assertSame('PP', trim((string) $x->query('//*[@data-avatar]')->item(0)?->textContent));
        self::assertSame(0, $x->query('//img[@data-avatar-img]')->length);
        $form = $x->query('//form[@data-picture-form]')->item(0);
        self::assertNotNull($form);
        self::assertSame('multipart/form-data', $form->getAttribute('enctype'));
        self::assertSame('image/png,image/jpeg,image/webp', $x->query('.//input[@type="file"]/@accept', $form)->item(0)?->nodeValue);
        self::assertSame((string) PictureImage::MAX_BYTES, $x->query('.//input[@type="file"]/@data-max-bytes', $form)->item(0)?->nodeValue);
        self::assertSame(1, $x->query('.//input[@name="_csrf"]', $form)->length);
        self::assertSame(1, $x->query('.//input[@name="_once"]', $form)->length);
        self::assertSame(0, $x->query('//form[@data-picture-remove]')->length, 'nothing to remove yet');
    }

    public function testAnUploadedPictureShowsInTheHeaderTheMenuAndTheProfile(): void
    {
        $person = $this->plainUser();
        $session = $this->signIn($person);
        $saved = $this->upload($session, self::picture('jpeg'));
        self::assertSame([303, '/profile'], [$saved->status, $saved->headers['Location'] ?? null], $saved->body);

        $page = $this->browser($session, 'GET', '/profile');
        self::assertStringContainsString('Profile picture saved.', $page->body);
        $x = $this->dom($page);
        $version = (string) $this->db->value('SELECT version FROM user_avatars WHERE user_id = ?', [$person->id]);
        $src = '/profile/picture/' . $version;
        foreach (['//*[@data-avatar]//img', '//*[@data-account-avatar]//img', '//*[@data-picture-preview]//img'] as $where) {
            self::assertSame($src, $x->query($where . '/@src')->item(0)?->nodeValue, $where);
            self::assertSame('', $x->query($where . '/@alt')->item(0)?->nodeValue, "$where: decorative, the name is beside it");
        }
        self::assertSame(1, $x->query('//form[@data-picture-remove]')->length);

        // The same picture on a tenant page of a member.
        $tenant = $this->tenant('Acme');
        $this->services->membershipService()->create(Actor::system(), $tenant->publicId, ['email' => $person->email, 'role' => 'member']);
        $tenantPage = $this->dom($this->browser($this->signIn($person), 'GET', "/tenants/{$tenant->publicId}"));
        self::assertSame($src, $tenantPage->query('//*[@data-avatar]//img/@src')->item(0)?->nodeValue);
    }

    public function testThePictureIsServedOnlyToItsOwnerUnderItsCurrentVersionAndCachedLong(): void
    {
        $person = $this->plainUser();
        $session = $this->signIn($person);
        $this->upload($session, self::picture('png'));
        $version = (string) $this->db->value('SELECT version FROM user_avatars WHERE user_id = ?', [$person->id]);

        $served = $this->browser($session, 'GET', "/profile/picture/$version");
        self::assertSame(200, $served->status);
        self::assertSame('image/webp', $served->headers['Content-Type']);
        self::assertSame('private, max-age=31536000, immutable', $served->headers['Cache-Control']);
        self::assertSame('nosniff', $served->headers['X-Content-Type-Options']);
        self::assertSame("default-src 'none'", $served->headers['Content-Security-Policy']);
        self::assertSame([256, 256, IMAGETYPE_WEBP], array_slice((array) getimagesizefromstring($served->body), 0, 3));

        $stale = $this->browser($session, 'GET', '/profile/picture/0123456789abcdef');
        self::assertSame(404, $stale->status);
        self::assertSame('no-store', $stale->headers['Cache-Control']);
        self::assertSame(404, $this->browser($this->signIn($this->plainUser('sam@example.com')), 'GET', "/profile/picture/$version")->status, "someone else's picture is not theirs to load");
        $anonymous = $this->services->httpKernel()->handle(new Request('GET', "/profile/picture/$version", 'ui-anon0001'));
        self::assertSame([303, '/sign-in'], [$anonymous->status, $anonymous->headers['Location'] ?? null]);

        // A new upload makes a new URL; the old one is gone.
        $this->upload($session, self::picture('webp'));
        self::assertSame(404, $this->browser($session, 'GET', "/profile/picture/$version")->status);
    }

    public function testAWrongTypeAnOversizedFileAndAHostileImageAreRefusedOnThePage(): void
    {
        $person = $this->plainUser();
        $session = $this->signIn($person);

        $gif = $this->upload($session, self::picture('gif'));
        self::assertSame(422, $gif->status);
        self::assertSame('Only PNG, JPEG and WebP pictures can be used.', trim((string) $this->dom($gif)->query('//*[@data-error-for="picture"]')->item(0)?->textContent));

        $big = $this->upload($session, "\x89PNG\r\n\x1a\n" . str_repeat("\0", PictureImage::MAX_BYTES));
        self::assertSame(422, $big->status);
        self::assertSame('The picture is larger than 2 MB. Choose a smaller one.', trim((string) $this->dom($big)->query('//*[@data-error-for="picture"]')->item(0)?->textContent));

        $tooBigForPhp = $this->upload($session, null, UPLOAD_ERR_INI_SIZE, 11 * 1024 * 1024);
        self::assertSame(422, $tooBigForPhp->status);
        self::assertStringContainsString('larger than 2 MB', $tooBigForPhp->body);

        $nothing = $this->upload($session, null, UPLOAD_ERR_NO_FILE, 0);
        self::assertSame(422, $nothing->status);
        self::assertStringContainsString('Choose a picture to upload.', $nothing->body);

        // Code behind a PNG's signature, named like a picture: it does not decode, so nothing is stored.
        $hostile = $this->upload($session, "\x89PNG\r\n\x1a\n<?php system(\$_GET['c']); ?>");
        self::assertSame(422, $hostile->status);
        self::assertStringContainsString('could not be read as a picture', $hostile->body);
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM user_avatars'));

        // A real photo carrying metadata and a comment that looks like code: stored as pixels only.
        self::assertSame(303, $this->upload($session, self::jpegWithMetadata(6, 'GPS 55.67 12.56 mailkern-secret'))->status);
        $stored = (string) $this->db->value('SELECT image FROM user_avatars WHERE user_id = ?', [$person->id]);
        self::assertStringNotContainsString('mailkern-secret', $stored);
        self::assertStringNotContainsString('<?php', $stored);
    }

    public function testADoubleSubmitStoresThePictureOnce(): void
    {
        $person = $this->plainUser();
        $session = $this->signIn($person);
        $once = (string) $this->dom($this->browser($session, 'GET', '/profile'))->query('//form[@data-picture-form]//input[@name="_once"]/@value')->item(0)?->nodeValue;
        $first = $this->upload($session, self::picture('png'), UPLOAD_ERR_OK, null, $once);
        $version = (string) $this->db->value('SELECT version FROM user_avatars WHERE user_id = ?', [$person->id]);
        $second = $this->upload($session, self::picture('jpeg'), UPLOAD_ERR_OK, null, $once);
        self::assertSame([303, 303], [$first->status, $second->status]);
        self::assertSame($version, (string) $this->db->value('SELECT version FROM user_avatars WHERE user_id = ?', [$person->id]), 'the second submit did nothing');
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action = 'user.picture_updated'"));
        self::assertStringContainsString('This form was sent already', $this->browser($session, 'GET', '/profile')->body);
    }

    public function testRemoveBringsTheInitialsBack(): void
    {
        $person = $this->plainUser();
        $session = $this->signIn($person);
        $this->upload($session, self::picture('png'));
        $removed = $this->browser($session, 'POST', '/profile/picture/remove');
        self::assertSame([303, '/profile'], [$removed->status, $removed->headers['Location'] ?? null]);
        $page = $this->browser($session, 'GET', '/profile');
        self::assertStringContainsString('Profile picture removed.', $page->body);
        $x = $this->dom($page);
        self::assertSame(0, $x->query('//img[@data-avatar-img]')->length);
        self::assertSame('PP', trim((string) $x->query('//*[@data-avatar]')->item(0)?->textContent));
        self::assertSame(303, $this->browser($session, 'POST', '/profile/picture/remove')->status, 'a second remove is harmless');
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM user_avatars'));
    }

    public function testAnOperatorViewingAsAUserSeesTheirPictureButCannotChangeIt(): void
    {
        $tenant = $this->tenant('Acme');
        $target = $this->member($tenant, 'owner', 'mailkern-target@example.com');
        $this->upload($this->signIn($target), self::picture('png'));
        $version = (string) $this->db->value('SELECT version FROM user_avatars WHERE user_id = ?', [$target->id]);

        $operator = $this->signIn($this->operator());
        $form = $this->browser($operator, 'POST', "/users/{$target->publicId}/view-as");
        $opened = $this->browser($operator, 'GET', (string) $form->headers['Location']);
        $token = null;
        foreach ($opened->cookies as $raw) {
            if (str_starts_with($raw, SessionAuth::COOKIE . '=')) {
                $token = explode(';', substr($raw, strlen(SessionAuth::COOKIE) + 1), 2)[0];
            }
        }
        self::assertNotNull($token);
        $as = ['token' => $token, 'csrf' => $this->services->sessionAuth()->csrfToken($token)];

        $x = $this->dom($this->browser($as, 'GET', '/profile'));
        self::assertSame("/profile/picture/$version", $x->query('//*[@data-avatar]//img/@src')->item(0)?->nodeValue, "the viewed user's picture");
        self::assertSame(0, $x->query('//form[@data-picture-form]')->length);
        self::assertSame(0, $x->query('//form[@data-picture-remove]')->length);
        self::assertSame(200, $this->browser($as, 'GET', "/profile/picture/$version")->status);

        self::assertSame(422, $this->upload($as, self::picture('jpeg'))->status);
        $this->browser($as, 'POST', '/profile/picture/remove');
        self::assertSame($version, (string) $this->db->value('SELECT version FROM user_avatars WHERE user_id = ?', [$target->id]), 'unchanged');
    }

    public function testThePictureGoesWhenThePersonIsErased(): void
    {
        $this->operator();
        $person = $this->plainUser();
        $this->upload($this->signIn($person), self::picture('png'));
        $service = $this->services->userService();
        $service->delete(Actor::system(), $person->publicId);
        $preview = $service->previewHardDelete(Actor::system(), $person->publicId);
        self::assertSame(1, array_column($preview['will_delete'], 'count', 'type')['profile_picture']);
        $service->hardDelete(Actor::system(), $person->publicId, $preview['confirm_token']);
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM user_avatars'));
    }

    public function testATenantEraseTakesThePicturesOfThePeopleItLeavesWithoutATenant(): void
    {
        $tenant = $this->tenant('Acme');
        $other = $this->tenant('Other');
        $only = $this->member($tenant, 'owner', 'only-here@example.com');
        $both = $this->member($tenant, 'member', 'in-both@example.com');
        $this->services->membershipService()->create(Actor::system(), $other->publicId, ['email' => $both->email, 'role' => 'member']);
        $outsider = $this->member($other, 'owner', 'outsider@example.com');
        $operator = $this->operator();
        foreach ([$only, $both, $outsider, $operator] as $user) {
            $this->upload($this->signIn($user), self::picture('png'));
        }

        $op = $this->operatorActor();
        $service = $this->services->tenantService();
        $service->delete($op, $tenant->publicId);
        $preview = $service->previewHardDelete($op, $tenant->publicId);
        self::assertSame(1, array_column($preview['will_delete'], 'count', 'type')['profile_picture']);
        $service->hardDelete($op, $tenant->publicId, $preview['confirm_token']);

        $left = array_map('intval', $this->db->column('SELECT user_id FROM user_avatars ORDER BY user_id'));
        self::assertSame([$both->id, $outsider->id, $operator->id], $left, 'only the person left without any tenant loses the picture');
        self::assertNotNull($this->db->value('SELECT id FROM users WHERE id = ?', [$only->id]), 'the person stays');
    }

    /**
     * The profile page's upload form, sent with a file as a browser sends multipart: the bytes in Request::$files.
     *
     * @param array{token: string, csrf: string} $session
     */
    private function upload(array $session, ?string $bytes, int $error = UPLOAD_ERR_OK, ?int $size = null, ?string $once = null): Response
    {
        $form = ['_csrf' => $session['csrf']] + ($once === null ? [] : ['_once' => $once]);
        $files = ['picture' => ['error' => $error, 'size' => $size ?? strlen((string) $bytes), 'bytes' => $error === UPLOAD_ERR_OK ? $bytes : null]];
        return $this->services->httpKernel()->handle(new Request('POST', '/profile/picture', 'ui-' . bin2hex(random_bytes(4)), ['user-agent' => 'PHPUnit browser', 'host' => 'mailkern.example', 'content-type' => 'multipart/form-data; boundary=x'], [], '', [SessionAuth::COOKIE => $session['token']], $form, '10.0.0.4', null, $files));
    }
}
