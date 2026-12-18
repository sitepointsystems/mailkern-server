<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\PictureFixtures;

/** A person's own profile picture through the API (work item #737): /v1/me/picture and its image. */
final class MePictureApiTest extends AppTestCase
{
    use PictureFixtures;

    public function testAPersonUploadsReadsAndRemovesTheirPicture(): void
    {
        $session = $this->signIn($this->plainUser());
        $none = $this->httpAs($session, 'GET', '/v1/me/picture');
        self::assertSame(404, $none->status);
        $this->assertMatchesResponseSchema('me.picture.get', 404, $none->data());
        self::assertSame(404, $this->httpAs($session, 'GET', '/v1/me/picture/image')->status);

        $put = $this->httpAs($session, 'PUT', '/v1/me/picture', ['image' => base64_encode(self::picture('png'))]);
        self::assertSame(200, $put->status, $put->body);
        $this->assertMatchesResponseSchema('me.picture.put', 200, $put->data());
        $version = $put->data()['version'];

        $got = $this->httpAs($session, 'GET', '/v1/me/picture');
        $this->assertMatchesResponseSchema('me.picture.get', 200, $got->data());
        self::assertSame([$version, 'image/webp', 256, 256], [$got->data()['version'], $got->data()['content_type'], $got->data()['width'], $got->data()['height']]);

        $image = $this->httpAs($session, 'GET', '/v1/me/picture/image');
        $this->assertMatchesResponseSchema('me.picture.image', 200, $image->data());
        $bytes = base64_decode($image->data()['data'], true);
        self::assertIsString($bytes);
        self::assertSame([256, 256, IMAGETYPE_WEBP], array_slice((array) getimagesizefromstring($bytes), 0, 3));

        $again = $this->httpAs($session, 'PUT', '/v1/me/picture', ['image' => base64_encode(self::picture('jpeg'))]);
        self::assertNotSame($version, $again->data()['version'], 'every upload has a new version');
        self::assertSame(1, (int) $this->db->value('SELECT COUNT(*) FROM user_avatars'), 'one picture per person');

        $deleted = $this->httpAs($session, 'DELETE', '/v1/me/picture');
        self::assertSame(204, $deleted->status, $deleted->body);
        self::assertSame(404, $this->httpAs($session, 'GET', '/v1/me/picture')->status);
        self::assertSame(204, $this->httpAs($session, 'DELETE', '/v1/me/picture')->status, 'removing nothing is harmless');

        $actions = $this->db->column("SELECT action FROM audit_events WHERE action LIKE 'user.picture_%' ORDER BY id");
        self::assertSame(['user.picture_updated', 'user.picture_updated', 'user.picture_removed'], $actions);
    }

    public function testEachPersonReachesOnlyTheirOwnPicture(): void
    {
        $pat = $this->signIn($this->plainUser());
        $sam = $this->signIn($this->plainUser('sam@example.com'));
        $this->httpAs($pat, 'PUT', '/v1/me/picture', ['image' => base64_encode(self::picture('png'))]);
        self::assertSame(404, $this->httpAs($sam, 'GET', '/v1/me/picture')->status);
        self::assertSame(404, $this->httpAs($sam, 'GET', '/v1/me/picture/image')->status);
        $this->httpAs($sam, 'DELETE', '/v1/me/picture');
        self::assertSame(200, $this->httpAs($pat, 'GET', '/v1/me/picture')->status, "another person's removal does not touch it");
    }

    public function testAnApiKeyHasNoPicture(): void
    {
        $key = $this->key($this->tenant());
        foreach ([['GET', '/v1/me/picture', null], ['GET', '/v1/me/picture/image', null], ['PUT', '/v1/me/picture', ['image' => 'aGk=']], ['DELETE', '/v1/me/picture', null]] as [$method, $path, $body]) {
            $refused = $this->http($method, $path, $key['secret'], $body);
            self::assertSame([403, 'user_required'], [$refused->status, $refused->data()['code'] ?? null], "$method $path");
        }
    }

    public function testABadUploadIsA422OnTheImageField(): void
    {
        $session = $this->signIn($this->plainUser());
        $cases = [
            'picture_type' => base64_encode(self::picture('gif')),
            'picture_undecodable' => base64_encode("\x89PNG\r\n\x1a\n" . random_bytes(64)),
            'picture_encoding' => 'not base64 at all!',
            'picture_empty' => '',
        ];
        foreach ($cases as $code => $image) {
            $refused = $this->httpAs($session, 'PUT', '/v1/me/picture', ['image' => $image]);
            self::assertSame(422, $refused->status, $code);
            $this->assertMatchesResponseSchema('me.picture.put', 422, $refused->data());
            self::assertSame([$code, '/image'], [$refused->data()['errors'][0]['code'], $refused->data()['errors'][0]['pointer']]);
        }
        $tooLong = $this->httpAs($session, 'PUT', '/v1/me/picture', ['image' => str_repeat('A', 2796208)]);
        self::assertSame(422, $tooLong->status, 'more than 2 MB of base64 fails the schema');
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM user_avatars'));
    }
}
