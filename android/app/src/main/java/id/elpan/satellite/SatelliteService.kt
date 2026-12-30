package id.elpan.satellite

import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.app.Service
import android.content.Intent
import android.content.pm.ServiceInfo
import android.os.Build
import android.os.IBinder
import android.os.PowerManager
import android.util.Log
import id.elpan.satellite.mobile.Mobile

/**
 * Dedicated mode: a foreground service (type specialUse, a persistent
 * notification) that keeps the satellite running, rounds at the config's
 * intervals. It holds a partial wake lock, so that the rounds keep their
 * schedule with the screen off: dedicated mode is for a spare phone on a
 * charger.
 */
class SatelliteService : Service() {

    private var wakeLock: PowerManager.WakeLock? = null
    private var started = false
    private val ui = android.os.Handler(android.os.Looper.getMainLooper())

    // The update check (at most daily, on unmetered networks), tried every 6 h.
    private val updateCheck: Runnable = object : Runnable {
        override fun run() {
            Thread { UpdateCheck.maybeCheck(this@SatelliteService) }.start()
            ui.postDelayed(this, 6 * 60 * 60 * 1000L)
        }
    }

    override fun onBind(intent: Intent?): IBinder? = null

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        startForegroundNotification()
        val cfg = Satellite.config(this)
        if (cfg == null || Satellite.mode(this) != Satellite.MODE_DEDICATED) {
            stopSelf()
            return START_NOT_STICKY
        }
        if (wakeLock == null) {
            wakeLock = getSystemService(PowerManager::class.java)
                .newWakeLock(PowerManager.PARTIAL_WAKE_LOCK, "elpan-satellite:dedicated")
                .apply { setReferenceCounted(false); acquire() }
        }
        if (!started) {
            try {
                Mobile.start(Satellite.host(this), cfg) // replaces whatever ran
                started = true
                Log.i(TAG, "dedicated mode started")
            } catch (e: Exception) {
                Log.e(TAG, "cannot start: $e")
                stopSelf()
                return START_NOT_STICKY
            }
        }
        ui.removeCallbacks(updateCheck)
        ui.post(updateCheck)
        return START_STICKY
    }

    private fun startForegroundNotification() {
        val nm = getSystemService(NotificationManager::class.java)
        nm.createNotificationChannel(
            NotificationChannel(CHANNEL, "Dedicated mode", NotificationManager.IMPORTANCE_LOW)
        )
        val open = PendingIntent.getActivity(
            this, 0, Intent(this, MainActivity::class.java), PendingIntent.FLAG_IMMUTABLE
        )
        val n = Notification.Builder(this, CHANNEL)
            .setSmallIcon(R.drawable.ic_stat_satellite)
            .setContentTitle(getString(R.string.app_name))
            .setContentText("Measuring the servers from this phone's networks")
            .setContentIntent(open)
            .setOngoing(true)
            .build()
        if (Build.VERSION.SDK_INT >= 34) {
            startForeground(NOTIFICATION, n, ServiceInfo.FOREGROUND_SERVICE_TYPE_SPECIAL_USE)
        } else {
            startForeground(NOTIFICATION, n)
        }
    }

    override fun onDestroy() {
        ui.removeCallbacks(updateCheck)
        // Stop cancels the rounds, waits for them (quickly: their dials are
        // cancelled) and releases the cellular network.
        if (started && Mobile.running() == Mobile.ModeDedicated) Mobile.stop()
        started = false
        wakeLock?.release()
        wakeLock = null
        Log.i(TAG, "dedicated mode stopped")
        super.onDestroy()
    }

    companion object {
        const val TAG = AndroidHost.TAG
        const val CHANNEL = "dedicated"
        const val NOTIFICATION = 1
    }
}
