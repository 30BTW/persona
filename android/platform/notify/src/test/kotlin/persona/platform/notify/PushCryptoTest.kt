package persona.platform.notify

import android.app.Application
import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Assert.fail
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import java.math.BigInteger
import java.security.GeneralSecurityException
import java.security.KeyFactory
import java.security.KeyPair
import java.security.interfaces.ECPrivateKey
import java.security.interfaces.ECPublicKey
import java.security.spec.ECPrivateKeySpec
import java.util.Base64

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35])
class PushCryptoTest {
    // Throwaway deterministic RFC 9180 / Go crypto/hpke interop vectors sealed by Go `crypto/hpke`
    // for P-256 test scalar 0x0102...20 (not a secret; strictly for Go <-> Kotlin wire parity).
    private val interopPubX963B64 =
        "BFFcPW6545a5BNP+yn9U/c0MwemXvzddylFa0KbDtANfRTa+OlDzGPv5pUdZAqIhUCvvDVfgjFOyzApW8X2fk1Q="
    private val interopSealedLegacyB64 =
        "BH8iIV6ZwNKLDF8I2yAeXmo0+3g9w/K++VSldytWuIZYJP844OmBRNOw0sEYD9JfNxLJzlMQSAceYeRxr1vhC+D0OOiW3+sk2gh7u5aT337QHLSNsHxhpqtBAUA4jguEaYA6KbK7Ys/GJCzA15ZPPgUBms2FFGduJ6poe8ULm+L7EWy9XF3dAlMjConK4eF/ZX86Jlulvhz6egaG+7rLVD8WJH/95GPiP9bYEDUXw9gFUXJh+DtYm/kslAHaFXc6HFI="
    private val interopSealedPersonaB64 =
        "BNMGtO9y7Cn+Oz5UD8Gi0eT7DLh7NlQ/ZGi1obvbJ4wN36A+05FlyX3BlfSdBnZvYpSh2/wH0pCl+9NWIZfkpUq7IC5HFEjzeIbnvUQk51YaSxh4yOspq+Qr0fgdtbxX/JB1jvgX9NEDMbKuSl24iEP6Q/sI3wg0eK6L0C0zi2Sh89JdvMtm8kpCga7+VlOANEJ+kKWgs2n54kTnon07SWG3T2BvmO7qWsqrI/5/efQ7apUlw7R0M6nIB7UfbT85cvI="

    private fun interopKeyPair(): KeyPair {
        val pub = PushCrypto.decodePublicKeyX963(Base64.getDecoder().decode(interopPubX963B64))
        val scalar = ByteArray(32) { (it + 1).toByte() }
        val priv = KeyFactory.getInstance("EC")
            .generatePrivate(ECPrivateKeySpec(BigInteger(1, scalar), pub.params)) as ECPrivateKey
        return KeyPair(pub, priv)
    }

    @Test
    fun opensGoSealedHpkeVectorsForBothProtocolInfoContexts() {
        val pair = interopKeyPair()
        val now = 1_760_000_050L

        for (sealedB64 in listOf(interopSealedLegacyB64, interopSealedPersonaB64)) {
            val payload = PushCrypto.openPayloadFromBase64(sealedB64, pair, nowEpochSeconds = now)
            assertNotNull("failed to open Go HPKE vector", payload)
            assertEquals("ix_interop_1", payload!!.getString("interaction_id"))
            val alert = payload.getJSONObject("aps").getJSONObject("alert")
            assertEquals("Go Hub", alert.getString("title"))
            assertEquals("Sealed for Android", alert.getString("body"))
        }
    }

    @Test
    fun rejectsTamperedCiphertextWrongKeyAndExpiredPayload() {
        val pair = PushCrypto.generateKeyPair()
        val other = PushCrypto.generateKeyPair()
        val plain = """{"aps":{"alert":{"title":"Hi","body":"Secret"}},"iat":1760000000}""".toByteArray(Charsets.UTF_8)
        val sealed = PushCrypto.seal(pair.public as ECPublicKey, plain)

        assertArrayEquals(plain, PushCrypto.open(sealed, pair))

        // Flip a ciphertext bit -> authentication failure.
        val tampered = sealed.copyOf()
        tampered[tampered.lastIndex] = (tampered[tampered.lastIndex].toInt() xor 0x01).toByte()
        try {
            val _ = PushCrypto.open(tampered, pair)
            fail("expected GeneralSecurityException for tampered ciphertext")
        } catch (_: GeneralSecurityException) {
            // expected
        }

        // Wrong recipient key -> authentication failure.
        try {
            val _ = PushCrypto.open(sealed, other)
            fail("expected GeneralSecurityException for wrong key")
        } catch (_: GeneralSecurityException) {
            // expected
        }

        // Stale iat (>24h old) -> rejected by openPayload.
        assertNull(PushCrypto.openPayload(sealed, pair, nowEpochSeconds = 1_760_000_000L + PushCrypto.MAX_AGE_SECONDS + 1))
    }

    @Test
    fun pushKeyStorePersistsPerGroupKeyPairsAndPublicKeyFormat() {
        val app = ApplicationProvider.getApplicationContext<Application>()
        val passthrough = object : PushKeyWrapper {
            override fun wrap(plain: ByteArray): ByteArray = plain.reversedArray()
            override fun unwrap(wrapped: ByteArray): ByteArray = wrapped.reversedArray()
        }
        val store = PushKeyStore(app, wrapper = passthrough)
        val defaultPair = store.ensureKeyPair("")
        val secondPair = store.ensureKeyPair("work")

        assertEquals(
            PushCrypto.publicKeyBase64(defaultPair.public as ECPublicKey),
            store.publicKeyBase64(""),
        )
        val pubRaw = Base64.getDecoder().decode(store.publicKeyBase64(""))
        assertEquals(PushCrypto.ENCAPSULATED_KEY_LENGTH, pubRaw.size)
        assertEquals(0x04.toByte(), pubRaw[0])

        val all = store.allKeyPairs()
        assertEquals(listOf("", "work"), all.map { it.first })
        assertTrue(PushCrypto.publicKeyX963(all[1].second.public as ECPublicKey).contentEquals(
            PushCrypto.publicKeyX963(secondPair.public as ECPublicKey),
        ))

        val sealed = PushCrypto.seal(secondPair.public as ECPublicKey, "hello".toByteArray())
        assertArrayEquals("hello".toByteArray(), PushCrypto.open(sealed, store.loadKeyPair("work")!!))

        store.removeKey("work")
        assertNull(store.loadKeyPair("work"))
    }
}
