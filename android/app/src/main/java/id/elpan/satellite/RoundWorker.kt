package id.elpan.satellite

import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.content.Context
import android.util.Log
import androidx.work.ForegroundInfo
import androidx.work.Worker
import androidx.work.WorkerParameters
import id.elpan.satellite.mobile.Mobile

/**
 * Background mode's round: one round on each network (the Go core asks for
 * the cellular network and releases it, and keeps to the metered budget),
 * then done. Started by the while-idle alarm as an expedited job, or by the
 * periodic job (Background); at most one per Background.MIN_GAP_MS.
 */
class RoundWorker(ctx: Context, params: WorkerParameters) : Worker(ctx, params) {
    override fun doWork(): Result {
        val ctx = applicationContext
        val trigger = inputData.getString("trigger") ?: "periodic"
        val cfg = Satellite.config(ctx) ?: return Result.success()
        if (Satellite.mode(ctx) != Satellite.MODE_BACKGROUND) return Result.success()
        // The alarm chain again if its alarm was dropped (Samsung's freezer).
        Background.ensureAlarm(ctx)
        if (!Background.claim(ctx)) {
            Log.i(TAG, "background run ($trigger): skipped, one ran less than 10 min ago")
            return Result.success()
        }
        val r = try {
            Mobile.runOnce(Satellite.host(ctx), cfg, 170)
        } catch (e: Exception) {
            "error: ${e.message}"
        }
        if (r.startsWith("skipped")) {
            Background.unclaim(ctx) // nothing ran: the next trigger may
        } else {
            Background.finished(ctx, r, trigger)
        }
        Log.i(TAG, "background run ($trigger): $r")
        UpdateCheck.maybeCheck(ctx)
        return Result.success()
    }

    override fun onStopped() {
        if (Mobile.running() == Mobile.ModeBackground) Mobile.stop()
    }

    /**
     * Expedited work runs as a foreground service before Android 12, which
     * needs a notification; from Android 12 on it is a job and this is not
     * used.
     */
    override fun getForegroundInfo(): ForegroundInfo {
        val nm = applicationContext.getSystemService(NotificationManager::class.java)
        nm.createNotificationChannel(NotificationChannel(CHANNEL, "Background rounds", NotificationManager.IMPORTANCE_MIN))
        val n = Notification.Builder(applicationContext, CHANNEL)
            .setSmallIcon(R.drawable.ic_stat_satellite)
            .setContentTitle(applicationContext.getString(R.string.app_name))
            .setContentText("Measuring")
            .build()
        return ForegroundInfo(NOTIFICATION, n)
    }

    companion object {
        const val TAG = AndroidHost.TAG
        const val CHANNEL = "rounds"
        const val NOTIFICATION = 2
    }
}
