package persona.platform.notify

import android.content.Context
import android.security.keystore.KeyGenParameterSpec
import android.security.keystore.KeyProperties
import org.json.JSONObject
import persona.core.contracts.ProtocolCompatibility
import java.math.BigInteger
import java.security.GeneralSecurityException
import java.security.KeyFactory
import java.security.KeyPair
import java.security.KeyPairGenerator
import java.security.KeyStore
import java.security.SecureRandom
import java.security.interfaces.ECPrivateKey
import java.security.interfaces.ECPublicKey
import java.security.spec.ECGenParameterSpec
import java.security.spec.PKCS8EncodedKeySpec
import java.security.spec.X509EncodedKeySpec
import java.util.Base64
import javax.crypto.Cipher
import javax.crypto.KeyAgreement
import javax.crypto.KeyGenerator
import javax.crypto.Mac
import javax.crypto.SecretKey
import javax.crypto.spec.GCMParameterSpec
import javax.crypto.spec.SecretKeySpec
import kotlin.math.abs

/**
 * RFC 9180 HPKE Base Mode for Persona sealed pushes:
 * DHKEM(P-256, HKDF-SHA256) + HKDF-SHA256 + AES-256-GCM.
 * Wire-compatible with Go `server/internal/pushcrypto` and Apple `PushCrypto.swift`.
 */
object PushCrypto {
    const val ENCAPSULATED_KEY_LENGTH = 65
    const val TAG_LENGTH = 16
    const val MIN_SEALED_LENGTH = ENCAPSULATED_KEY_LENGTH + TAG_LENGTH
    const val MAX_AGE_SECONDS = 24L * 3600L

    private val VERSION_LABEL = "HPKE-v1".toByteArray(Charsets.US_ASCII)
    private val SUITE_ID_KEM = byteArrayOf('K'.code.toByte(), 'E'.code.toByte(), 'M'.code.toByte(), 0x00, 0x10)
    private val SUITE_ID_HPKE = byteArrayOf(
        'H'.code.toByte(), 'P'.code.toByte(), 'K'.code.toByte(), 'E'.code.toByte(),
        0x00, 0x10, // KEM: DHKEM(P-256, HKDF-SHA256)
        0x00, 0x01, // KDF: HKDF-SHA256
        0x00, 0x02, // AEAD: AES-256-GCM
    )
    private val LABEL_EAE_PRK = "eae_prk".toByteArray(Charsets.US_ASCII)
    private val LABEL_SHARED_SECRET = "shared_secret".toByteArray(Charsets.US_ASCII)
    private val LABEL_PSK_ID_HASH = "psk_id_hash".toByteArray(Charsets.US_ASCII)
    private val LABEL_INFO_HASH = "info_hash".toByteArray(Charsets.US_ASCII)
    private val LABEL_SECRET = "secret".toByteArray(Charsets.US_ASCII)
    private val LABEL_KEY = "key".toByteArray(Charsets.US_ASCII)
    private val LABEL_BASE_NONCE = "base_nonce".toByteArray(Charsets.US_ASCII)
    private val EMPTY = ByteArray(0)
    private val ZERO_SALT = ByteArray(32)

    // DER SubjectPublicKeyInfo prefix for an uncompressed 65-byte secp256r1 (P-256) public key.
    private val P256_X509_HEADER = byteArrayOf(
        0x30, 0x59,
        0x30, 0x13,
        0x06, 0x07, 0x2a, 0x86.toByte(), 0x48, 0xce.toByte(), 0x3d, 0x02, 0x01,
        0x06, 0x08, 0x2a, 0x86.toByte(), 0x48, 0xce.toByte(), 0x3d, 0x03, 0x01, 0x07,
        0x03, 0x42, 0x00,
    )

    fun generateKeyPair(): KeyPair {
        val gen = KeyPairGenerator.getInstance("EC")
        gen.initialize(ECGenParameterSpec("secp256r1"), SecureRandom())
        return gen.generateKeyPair()
    }

    /** Encodes a P-256 public key as a 65-byte X9.63 uncompressed point (`0x04 || X || Y`). */
    fun publicKeyX963(publicKey: ECPublicKey): ByteArray {
        val out = ByteArray(ENCAPSULATED_KEY_LENGTH)
        out[0] = 0x04
        writeCoordinate32(publicKey.w.affineX, out, 1)
        writeCoordinate32(publicKey.w.affineY, out, 33)
        return out
    }

    fun publicKeyBase64(publicKey: ECPublicKey): String =
        Base64.getEncoder().encodeToString(publicKeyX963(publicKey))

    fun decodePublicKeyX963(raw: ByteArray): ECPublicKey {
        if (raw.size != ENCAPSULATED_KEY_LENGTH || raw[0] != 0x04.toByte()) {
            throw GeneralSecurityException("invalid X9.63 P-256 public key")
        }
        val der = ByteArray(P256_X509_HEADER.size + raw.size)
        System.arraycopy(P256_X509_HEADER, 0, der, 0, P256_X509_HEADER.size)
        System.arraycopy(raw, 0, der, P256_X509_HEADER.size, raw.size)
        return KeyFactory.getInstance("EC").generatePublic(X509EncodedKeySpec(der)) as ECPublicKey
    }

    /** Seals [plaintext] to [recipientPublicKey] using HPKE Base Mode (used by cross-check and unit tests). */
    fun seal(
        recipientPublicKey: ECPublicKey,
        plaintext: ByteArray,
        info: ByteArray = ProtocolCompatibility.pushInfoContexts.first().toByteArray(Charsets.UTF_8),
    ): ByteArray {
        val ephemeral = generateKeyPair()
        val enc = publicKeyX963(ephemeral.public as ECPublicKey)
        val pkRm = publicKeyX963(recipientPublicKey)
        val dh = ecdh(ephemeral.private as ECPrivateKey, recipientPublicKey)
        val sharedSecret = extractAndExpand(dh, concat(enc, pkRm))
        val (key, nonce) = keyScheduleBase(sharedSecret, info)
        val cipher = Cipher.getInstance("AES/GCM/NoPadding")
        cipher.init(Cipher.ENCRYPT_MODE, SecretKeySpec(key, "AES"), GCMParameterSpec(TAG_LENGTH * 8, nonce))
        val ciphertext = cipher.doFinal(plaintext)
        return concat(enc, ciphertext)
    }

    /** Opens a sealed HPKE payload (`enc || ciphertext`), trying all supported protocol info contexts. */
    fun open(sealed: ByteArray, keyPair: KeyPair): ByteArray {
        if (sealed.size < MIN_SEALED_LENGTH) {
            throw GeneralSecurityException("sealed payload too short")
        }
        val enc = sealed.copyOfRange(0, ENCAPSULATED_KEY_LENGTH)
        val ciphertext = sealed.copyOfRange(ENCAPSULATED_KEY_LENGTH, sealed.size)
        val ephemeralPub = decodePublicKeyX963(enc)
        val pkRm = publicKeyX963(keyPair.public as ECPublicKey)
        val dh = ecdh(keyPair.private as ECPrivateKey, ephemeralPub)
        val sharedSecret = extractAndExpand(dh, concat(enc, pkRm))
        var lastFailure: GeneralSecurityException? = null
        for (ctx in ProtocolCompatibility.pushInfoContexts) {
            try {
                val (key, nonce) = keyScheduleBase(sharedSecret, ctx.toByteArray(Charsets.UTF_8))
                val cipher = Cipher.getInstance("AES/GCM/NoPadding")
                cipher.init(Cipher.DECRYPT_MODE, SecretKeySpec(key, "AES"), GCMParameterSpec(TAG_LENGTH * 8, nonce))
                return cipher.doFinal(ciphertext)
            } catch (failure: GeneralSecurityException) {
                lastFailure = failure
            }
        }
        throw lastFailure ?: GeneralSecurityException("HPKE open failed")
    }

    /** Opens [sealed] and verifies JSON format plus the 24-hour `iat` replay window. */
    fun openPayload(
        sealed: ByteArray,
        keyPair: KeyPair,
        nowEpochSeconds: Long = System.currentTimeMillis() / 1000L,
    ): JSONObject? {
        val plain = runCatching { open(sealed, keyPair) }.getOrNull() ?: return null
        val obj = runCatching { JSONObject(String(plain, Charsets.UTF_8)) }.getOrNull() ?: return null
        if (!obj.has("iat") || obj.isNull("iat")) return null
        val iat = runCatching { obj.getLong("iat") }.getOrNull() ?: return null
        if (abs(nowEpochSeconds - iat) > MAX_AGE_SECONDS) return null
        return obj
    }

    fun openPayloadFromBase64(
        sealedBase64: String,
        keyPair: KeyPair,
        nowEpochSeconds: Long = System.currentTimeMillis() / 1000L,
    ): JSONObject? {
        val bytes = runCatching { Base64.getMimeDecoder().decode(sealedBase64) }.getOrNull() ?: return null
        return openPayload(bytes, keyPair, nowEpochSeconds)
    }

    private fun ecdh(privateKey: ECPrivateKey, publicKey: ECPublicKey): ByteArray {
        val agreement = KeyAgreement.getInstance("ECDH")
        agreement.init(privateKey)
        agreement.doPhase(publicKey, true)
        val raw = agreement.generateSecret()
        if (raw.size == 32) return raw
        val fixed = ByteArray(32)
        if (raw.size > 32) {
            System.arraycopy(raw, raw.size - 32, fixed, 0, 32)
        } else {
            System.arraycopy(raw, 0, fixed, 32 - raw.size, raw.size)
        }
        return fixed
    }

    private fun extractAndExpand(dh: ByteArray, kemContext: ByteArray): ByteArray {
        val eaePrk = labeledExtract(SUITE_ID_KEM, EMPTY, LABEL_EAE_PRK, dh)
        return labeledExpand(SUITE_ID_KEM, eaePrk, LABEL_SHARED_SECRET, kemContext, 32)
    }

    private fun keyScheduleBase(sharedSecret: ByteArray, info: ByteArray): Pair<ByteArray, ByteArray> {
        val pskIdHash = labeledExtract(SUITE_ID_HPKE, EMPTY, LABEL_PSK_ID_HASH, EMPTY)
        val infoHash = labeledExtract(SUITE_ID_HPKE, EMPTY, LABEL_INFO_HASH, info)
        val context = concat(byteArrayOf(0x00), pskIdHash, infoHash)
        val secret = labeledExtract(SUITE_ID_HPKE, sharedSecret, LABEL_SECRET, EMPTY)
        val key = labeledExpand(SUITE_ID_HPKE, secret, LABEL_KEY, context, 32)
        val baseNonce = labeledExpand(SUITE_ID_HPKE, secret, LABEL_BASE_NONCE, context, 12)
        return key to baseNonce
    }

    private fun labeledExtract(suiteId: ByteArray, salt: ByteArray, label: ByteArray, ikm: ByteArray): ByteArray {
        val effectiveSalt = if (salt.isEmpty()) ZERO_SALT else salt
        return hmacSha256(effectiveSalt, concat(VERSION_LABEL, suiteId, label, ikm))
    }

    private fun labeledExpand(suiteId: ByteArray, prk: ByteArray, label: ByteArray, info: ByteArray, length: Int): ByteArray {
        val labeledInfo = concat(i2osp2(length), VERSION_LABEL, suiteId, label, info)
        val out = ByteArray(length)
        var t = EMPTY
        var offset = 0
        var counter = 1
        while (offset < length) {
            t = hmacSha256(prk, concat(t, labeledInfo, byteArrayOf(counter.toByte())))
            val take = minOf(t.size, length - offset)
            System.arraycopy(t, 0, out, offset, take)
            offset += take
            counter++
        }
        return out
    }

    private fun hmacSha256(key: ByteArray, data: ByteArray): ByteArray {
        val mac = Mac.getInstance("HmacSHA256")
        mac.init(SecretKeySpec(key, "HmacSHA256"))
        return mac.doFinal(data)
    }

    private fun i2osp2(value: Int): ByteArray = byteArrayOf(((value ushr 8) and 0xff).toByte(), (value and 0xff).toByte())

    private fun writeCoordinate32(value: BigInteger, dst: ByteArray, offset: Int) {
        val bytes = value.toByteArray()
        val srcStart = if (bytes.size > 32) bytes.size - 32 else 0
        val length = bytes.size - srcStart
        val dstStart = offset + (32 - length)
        System.arraycopy(bytes, srcStart, dst, dstStart, length)
    }

    private fun concat(vararg parts: ByteArray): ByteArray {
        var total = 0
        for (part in parts) total += part.size
        val out = ByteArray(total)
        var pos = 0
        for (part in parts) {
            System.arraycopy(part, 0, out, pos, part.size)
            pos += part.size
        }
        return out
    }
}

/** Wraps and unwraps private push key material stored on disk. */
interface PushKeyWrapper {
    fun wrap(plain: ByteArray): ByteArray
    fun unwrap(wrapped: ByteArray): ByteArray
}

/** Encrypts persisted P-256 push keys under a non-exportable Android Keystore AES-256-GCM master key. */
class AndroidKeyStorePushKeyWrapper(
    private val alias: String = DEFAULT_ALIAS,
) : PushKeyWrapper {
    private fun masterKey(): SecretKey {
        val ks = KeyStore.getInstance(ANDROID_KEYSTORE).apply { load(null) }
        (ks.getKey(alias, null) as? SecretKey)?.let { return it }
        val gen = KeyGenerator.getInstance(KeyProperties.KEY_ALGORITHM_AES, ANDROID_KEYSTORE)
        gen.init(
            KeyGenParameterSpec.Builder(alias, KeyProperties.PURPOSE_ENCRYPT or KeyProperties.PURPOSE_DECRYPT)
                .setBlockModes(KeyProperties.BLOCK_MODE_GCM)
                .setEncryptionPaddings(KeyProperties.ENCRYPTION_PADDING_NONE)
                .setKeySize(256)
                .build(),
        )
        return gen.generateKey()
    }

    override fun wrap(plain: ByteArray): ByteArray {
        val cipher = Cipher.getInstance("AES/GCM/NoPadding")
        cipher.init(Cipher.ENCRYPT_MODE, masterKey())
        val iv = cipher.iv
        val ciphertext = cipher.doFinal(plain)
        return ByteArray(1 + iv.size + ciphertext.size).apply {
            this[0] = iv.size.toByte()
            System.arraycopy(iv, 0, this, 1, iv.size)
            System.arraycopy(ciphertext, 0, this, 1 + iv.size, ciphertext.size)
        }
    }

    override fun unwrap(wrapped: ByteArray): ByteArray {
        if (wrapped.size < 2) throw GeneralSecurityException("wrapped key too short")
        val ivLen = wrapped[0].toInt() and 0xff
        if (wrapped.size <= 1 + ivLen) throw GeneralSecurityException("invalid wrapped key iv")
        val iv = wrapped.copyOfRange(1, 1 + ivLen)
        val ciphertext = wrapped.copyOfRange(1 + ivLen, wrapped.size)
        val cipher = Cipher.getInstance("AES/GCM/NoPadding")
        cipher.init(Cipher.DECRYPT_MODE, masterKey(), GCMParameterSpec(128, iv))
        return cipher.doFinal(ciphertext)
    }

    companion object {
        private const val ANDROID_KEYSTORE = "AndroidKeyStore"
        const val DEFAULT_ALIAS = "persona.push.hpke.master"
    }
}

/**
 * Persists one P-256 HPKE keypair per hub group in device-local preferences with private keys wrapped by [wrapper].
 * Group `""` is the default hub group.
 */
class PushKeyStore(
    context: Context,
    private val wrapper: PushKeyWrapper = AndroidKeyStorePushKeyWrapper(),
) {
    private val prefs = context.applicationContext.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
    private val encoder = Base64.getEncoder()
    private val decoder = Base64.getDecoder()

    @Synchronized
    fun ensureKeyPair(group: String = ""): KeyPair {
        loadKeyPair(group)?.let { return it }
        val pair = PushCrypto.generateKeyPair()
        val privWrapped = wrapper.wrap(pair.private.encoded)
        val pubX963 = PushCrypto.publicKeyX963(pair.public as ECPublicKey)
        prefs.edit()
            .putString(privKey(group), encoder.encodeToString(privWrapped))
            .putString(pubKey(group), encoder.encodeToString(pubX963))
            .commit()
        return loadKeyPair(group) ?: pair
    }

    @Synchronized
    fun loadKeyPair(group: String = ""): KeyPair? {
        val privB64 = prefs.getString(privKey(group), null) ?: return null
        val pubB64 = prefs.getString(pubKey(group), null) ?: return null
        return runCatching {
            val privBytes = wrapper.unwrap(decoder.decode(privB64))
            val pubBytes = decoder.decode(pubB64)
            val factory = KeyFactory.getInstance("EC")
            val priv = factory.generatePrivate(PKCS8EncodedKeySpec(privBytes)) as ECPrivateKey
            val pub = PushCrypto.decodePublicKeyX963(pubBytes)
            KeyPair(pub, priv)
        }.getOrNull()
    }

    @Synchronized
    fun allKeyPairs(): List<Pair<String, KeyPair>> {
        val groups = prefs.all.keys
            .filter { it.startsWith(PRIV_PREFIX) }
            .map { it.removePrefix(PRIV_PREFIX) }
            .sortedWith(compareBy({ it.isNotEmpty() }, { it }))
        return groups.mapNotNull { group -> loadKeyPair(group)?.let { group to it } }
    }

    fun publicKeyBase64(group: String = ""): String =
        PushCrypto.publicKeyBase64(ensureKeyPair(group).public as ECPublicKey)

    @Synchronized
    fun removeKey(group: String) {
        prefs.edit()
            .remove(privKey(group))
            .remove(pubKey(group))
            .commit()
    }

    private fun privKey(group: String) = "$PRIV_PREFIX$group"
    private fun pubKey(group: String) = "$PUB_PREFIX$group"

    companion object {
        private const val PREFS_NAME = "persona.push.keys"
        private const val PRIV_PREFIX = "priv:"
        private const val PUB_PREFIX = "pub:"
    }
}
