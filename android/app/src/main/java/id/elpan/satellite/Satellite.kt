package id.elpan.satellite

import android.content.Context
import android.content.Intent
import android.os.Build
import android.util.Log
import id.elpan.satellite.mobile.Mobile
import org.json.JSONObject
import java.io.File

/** The app's settings and the choice between background and dedicated mode. */
object Satellite {
    const val TAG = AndroidHost.TAG
    const val MODE_BACKGROUND = "background"
    const val MODE_DEDICATED = "dedicated"

    @Volatile private var hostInstance: AndroidHost? = null

    fun host(ctx: Context): AndroidHost =
        hostInstance ?: synchronized(this) {
            hostInstance ?: AndroidHost(ctx.applicationContext).also { hostInstance = it }
        }

    private fun prefs(ctx: Context) = ctx.getSharedPreferences("satellite", Context.MODE_PRIVATE)

    /** The central server the user entered or scanned ("" before): nothing is built in. */
    fun endpoint(ctx: Context): String = prefs(ctx).getString("endpoint", null) ?: ""
    fun setEndpoint(ctx: Context, e: String) = prefs(ctx).edit().putString("endpoint", e).apply()

    /** The first-run privacy notice was read and accepted. */
    fun privacyAccepted(ctx: Context): Boolean = prefs(ctx).getBoolean("privacy", false)
    fun acceptPrivacy(ctx: Context) = prefs(ctx).edit().putBoolean("privacy", true).apply()

    /** The user asked to register: nothing is sent before. */
    fun joined(ctx: Context): Boolean = prefs(ctx).getBoolean("joined", false)
    fun join(ctx: Context) = prefs(ctx).edit().putBoolean("joined", true).apply()
    fun mode(ctx: Context): String = prefs(ctx).getString("mode", MODE_BACKGROUND) ?: MODE_BACKGROUND
    fun setMode(ctx: Context, m: String) = prefs(ctx).edit().putString("mode", m).apply()

    fun hardware(): String = "${Build.MANUFACTURER} ${Build.MODEL}, Android ${Build.VERSION.RELEASE}"

    /** The state directory: not backed up, so no copy carries the identity elsewhere. */
    fun dir(ctx: Context): File = File(ctx.noBackupFilesDir, "satellite")

    /** The Go core's config, or null before the user registered. */
    fun config(ctx: Context): String? {
        if (!privacyAccepted(ctx) || !joined(ctx)) return null
        val e = endpoint(ctx).ifEmpty { return null }
        return JSONObject()
            .put("endpoint", e)
            .put("dir", dir(ctx).absolutePath)
            .put("hardware", hardware())
            .toString()
    }

    /** Puts the chosen mode in place: the periodic job, or the foreground service. */
    fun apply(ctx: Context) {
        val app = ctx.applicationContext
        if (config(app) == null) return
        if (mode(app) == MODE_DEDICATED) {
            Background.stop(app)
            app.startForegroundService(Intent(app, SatelliteService::class.java))
            Log.i(TAG, "dedicated mode")
        } else {
            app.stopService(Intent(app, SatelliteService::class.java))
            Background.start(app)
            Log.i(TAG, "background mode")
        }
    }

    /** Registers now (while the app is open) in background mode. */
    fun registerNow(ctx: Context) {
        val cfg = config(ctx) ?: return
        if (mode(ctx) == MODE_DEDICATED) return // the service registers
        try {
            Mobile.startRegistration(host(ctx), cfg)
        } catch (e: Exception) {
            Log.w(TAG, "registration: $e")
        }
    }

    fun version(): String = Mobile.version()
}
