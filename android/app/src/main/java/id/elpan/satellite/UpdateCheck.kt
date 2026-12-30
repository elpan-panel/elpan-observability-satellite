package id.elpan.satellite

import android.content.Context
import android.net.ConnectivityManager
import android.net.Uri
import android.util.Log
import id.elpan.satellite.mobile.Mobile
import org.json.JSONObject
import java.net.HttpURLConnection
import java.net.URL

/**
 * Looks for a newer release where the operator publishes it: the central
 * server's config names the app's latest.json (updates.android:
 * {"versionCode": N, "versionName": "…", "url": "…apk", "sha256": "…"}).
 * Nothing is built in: no such setting, no check. At most once a day and
 * only on an unmetered network (Wi-Fi). It never installs anything: the app
 * shows "update available" and opens the URL in the browser.
 */
object UpdateCheck {
    private const val DAY_MS = 24 * 60 * 60 * 1000L

    data class Update(val versionCode: Int, val versionName: String, val url: String, val sha256: String)

    private fun prefs(ctx: Context) = ctx.getSharedPreferences("update", Context.MODE_PRIVATE)

    /** Checks if a day has passed since the last check and the network is unmetered. Not on the main thread. */
    fun maybeCheck(ctx: Context) {
        val cfg = Satellite.config(ctx) ?: return
        val latest = try {
            Mobile.updateURL(Satellite.host(ctx), cfg)
        } catch (e: Exception) {
            ""
        }
        if (latest.isEmpty()) return // the operator publishes no updates (or no config yet)
        val p = prefs(ctx)
        val now = System.currentTimeMillis()
        if (now - p.getLong("checked", 0) < DAY_MS) return
        val cm = ctx.getSystemService(ConnectivityManager::class.java)
        if (cm.activeNetwork == null || cm.isActiveNetworkMetered) return
        try {
            val c = URL(latest).openConnection() as HttpURLConnection
            c.connectTimeout = 15000
            c.readTimeout = 15000
            c.setRequestProperty("User-Agent", "elpan-satellite-android/${BuildConfig.VERSION_NAME}")
            val body = try {
                if (c.responseCode != 200) throw RuntimeException("HTTP ${c.responseCode}")
                c.inputStream.use { it.readBytes().take(16384).toByteArray().toString(Charsets.UTF_8) }
            } finally {
                c.disconnect()
            }
            val j = JSONObject(body)
            val url = j.getString("url")
            // Only an https download from the same server as the latest.json.
            if (Uri.parse(url).scheme != "https" || Uri.parse(url).host != Uri.parse(latest).host) {
                throw RuntimeException("unexpected download URL $url")
            }
            p.edit()
                .putLong("checked", now)
                .putInt("versionCode", j.getInt("versionCode"))
                .putString("versionName", j.optString("versionName"))
                .putString("url", url)
                .putString("sha256", j.optString("sha256"))
                .apply()
            Log.i(AndroidHost.TAG, "update check: latest ${j.optString("versionName")} (${j.getInt("versionCode")}), this ${BuildConfig.VERSION_NAME} (${BuildConfig.VERSION_CODE})")
        } catch (e: Exception) {
            // Try again in a day; nothing else depends on it.
            p.edit().putLong("checked", now).apply()
            Log.i(AndroidHost.TAG, "update check failed: $e")
        }
    }

    /** The newer release, if the last check found one. */
    fun available(ctx: Context): Update? {
        val p = prefs(ctx)
        val code = p.getInt("versionCode", 0)
        if (code <= BuildConfig.VERSION_CODE) return null
        val url = p.getString("url", null) ?: return null
        return Update(code, p.getString("versionName", "") ?: "", url, p.getString("sha256", "") ?: "")
    }
}
