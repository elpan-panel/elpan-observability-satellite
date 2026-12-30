package id.elpan.satellite

import android.content.Context
import android.net.ConnectivityManager
import android.net.Network
import android.net.NetworkCapabilities
import android.net.NetworkRequest
import android.os.Build
import android.security.keystore.KeyGenParameterSpec
import android.security.keystore.KeyProperties
import android.telephony.SubscriptionManager
import android.telephony.TelephonyManager
import android.util.Log
import id.elpan.satellite.mobile.Host
import org.json.JSONArray
import org.json.JSONObject
import java.security.KeyStore
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import javax.crypto.Cipher
import javax.crypto.KeyGenerator
import javax.crypto.SecretKey
import javax.crypto.spec.GCMParameterSpec

/**
 * What only Android can do, for the Go core: describe a network, request
 * and release the cellular network, seal the secret under a Keystore key,
 * log. Called from Go's threads, never the main thread.
 */
class AndroidHost(context: Context) : Host {

    private val ctx = context.applicationContext
    private val cm = ctx.getSystemService(ConnectivityManager::class.java)
    private val lock = Any()
    @Volatile private var cell: Network? = null
    private var cellCallback: ConnectivityManager.NetworkCallback? = null

    // ---- networks ----

    private fun activeDataSubscription(): Int =
        if (Build.VERSION.SDK_INT >= 30) SubscriptionManager.getActiveDataSubscriptionId()
        else SubscriptionManager.getDefaultDataSubscriptionId()

    override fun networkInfo(transport: String?): String = try {
        when (transport) {
            "cell" -> cellInfo()
            "wifi" -> wifiInfo()
            else -> "{}"
        }
    } catch (e: Exception) {
        Log.w(TAG, "networkInfo($transport): $e")
        "{}"
    }

    private fun describe(o: JSONObject, n: Network?) {
        if (n == null) {
            o.put("handle", 0)
            return
        }
        val lp = cm.getLinkProperties(n)
        val caps = cm.getNetworkCapabilities(n)
        if (lp == null || caps == null) { // lost meanwhile
            o.put("handle", 0)
            return
        }
        o.put("handle", n.networkHandle)
        o.put("interface", lp.interfaceName ?: "")
        o.put("addresses", JSONArray(lp.linkAddresses.map { it.toString() }))
        o.put("dns", JSONArray(lp.dnsServers.mapNotNull { it.hostAddress }))
        o.put("metered", !caps.hasCapability(NetworkCapabilities.NET_CAPABILITY_NOT_METERED))
    }

    private fun cellInfo(): String {
        val o = JSONObject()
        o.put("transport", "cell")
        val sub = activeDataSubscription()
        o.put("subscription", sub) // -1: no data SIM
        if (sub >= 0) {
            // The SIM that carries data; these getters need no permission.
            val tm = ctx.getSystemService(TelephonyManager::class.java).createForSubscriptionId(sub)
            o.put("carrier_name", tm.simOperatorName ?: "")
            val op = tm.simOperator ?: ""
            if (op.length >= 5) {
                o.put("mcc", op.substring(0, 3))
                o.put("mnc", op.substring(3))
            }
        }
        describe(o, cell)
        o.put("metered", true)
        return o.toString()
    }

    private fun wifiInfo(): String {
        val o = JSONObject()
        o.put("transport", "wifi")
        @Suppress("DEPRECATION")
        val wifi = cm.allNetworks.firstOrNull {
            val c = cm.getNetworkCapabilities(it)
            c != null && c.hasTransport(NetworkCapabilities.TRANSPORT_WIFI) &&
                !c.hasTransport(NetworkCapabilities.TRANSPORT_VPN) &&
                c.hasCapability(NetworkCapabilities.NET_CAPABILITY_INTERNET)
        }
        describe(o, wifi)
        return o.toString()
    }

    /**
     * Requests the cellular network and waits for it, then up to 3 s more
     * for it to be validated and to have DNS servers (a freshly brought-up
     * network settles before it is measured). 0 when it does not come: the
     * request is then released.
     */
    override fun acquireCellular(timeoutMs: Long): Long {
        if (activeDataSubscription() < 0) return 0
        releaseCellular()
        val latch = CountDownLatch(1)
        val cb = object : ConnectivityManager.NetworkCallback() {
            override fun onAvailable(network: Network) {
                cell = network
                latch.countDown()
            }

            override fun onLost(network: Network) {
                if (cell == network) cell = null
            }

            override fun onUnavailable() {
                latch.countDown()
            }
        }
        val req = NetworkRequest.Builder()
            .addTransportType(NetworkCapabilities.TRANSPORT_CELLULAR)
            .addCapability(NetworkCapabilities.NET_CAPABILITY_INTERNET)
            .build()
        val t0 = System.nanoTime()
        synchronized(lock) { cellCallback = cb }
        try {
            cm.requestNetwork(req, cb, timeoutMs.toInt().coerceAtLeast(1))
        } catch (e: Exception) {
            Log.w(TAG, "requestNetwork: $e")
            synchronized(lock) { cellCallback = null }
            return 0
        }
        latch.await(timeoutMs + 2000, TimeUnit.MILLISECONDS)
        val n = cell
        if (n == null) {
            Log.i(TAG, "cellular network not available after ${(System.nanoTime() - t0) / 1_000_000} ms")
            releaseCellular()
            return 0
        }
        val settle = System.nanoTime() + 3_000_000_000L
        while (System.nanoTime() < settle) {
            val caps = cm.getNetworkCapabilities(n)
            val lp = cm.getLinkProperties(n)
            if (caps?.hasCapability(NetworkCapabilities.NET_CAPABILITY_VALIDATED) == true &&
                lp?.dnsServers?.isNotEmpty() == true) break
            Thread.sleep(200)
        }
        Log.d(TAG, "cellular network $n up after ${(System.nanoTime() - t0) / 1_000_000} ms")
        return n.networkHandle
    }

    override fun releaseCellular() {
        val cb = synchronized(lock) { cellCallback.also { cellCallback = null } }
        cell = null
        if (cb != null) {
            try {
                cm.unregisterNetworkCallback(cb)
            } catch (_: IllegalArgumentException) {
                // already released (a timed-out request)
            }
        }
    }

    // ---- the secret, sealed under an Android Keystore key ----

    private fun key(): SecretKey {
        val ks = KeyStore.getInstance("AndroidKeyStore").apply { load(null) }
        (ks.getKey(KEY_ALIAS, null) as SecretKey?)?.let { return it }
        val gen = KeyGenerator.getInstance(KeyProperties.KEY_ALGORITHM_AES, "AndroidKeyStore")
        gen.init(
            KeyGenParameterSpec.Builder(KEY_ALIAS, KeyProperties.PURPOSE_ENCRYPT or KeyProperties.PURPOSE_DECRYPT)
                .setBlockModes(KeyProperties.BLOCK_MODE_GCM)
                .setEncryptionPaddings(KeyProperties.ENCRYPTION_PADDING_NONE)
                .setKeySize(256)
                .build()
        )
        return gen.generateKey()
    }

    override fun seal(data: ByteArray?): ByteArray {
        val c = Cipher.getInstance("AES/GCM/NoPadding")
        c.init(Cipher.ENCRYPT_MODE, key())
        val iv = c.iv
        return byteArrayOf(iv.size.toByte()) + iv + c.doFinal(data ?: ByteArray(0))
    }

    override fun open(data: ByteArray?): ByteArray {
        val d = data ?: throw IllegalArgumentException("nothing to open")
        val n = d[0].toInt()
        val c = Cipher.getInstance("AES/GCM/NoPadding")
        c.init(Cipher.DECRYPT_MODE, key(), GCMParameterSpec(128, d, 1, n))
        return c.doFinal(d, 1 + n, d.size - 1 - n)
    }

    override fun log(level: Long, msg: String?) {
        val p = when (level) {
            0L -> Log.DEBUG
            2L -> Log.WARN
            3L -> Log.ERROR
            else -> Log.INFO
        }
        Log.println(p, TAG, msg ?: "")
    }

    companion object {
        const val TAG = "ElpanSatellite"
        const val KEY_ALIAS = "elpan-satellite-secret"
    }
}
