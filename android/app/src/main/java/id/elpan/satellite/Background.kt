package id.elpan.satellite

import android.app.AlarmManager
import android.app.PendingIntent
import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.os.PowerManager
import android.os.SystemClock
import android.util.Log
import androidx.work.Constraints
import androidx.work.ExistingPeriodicWorkPolicy
import androidx.work.ExistingWorkPolicy
import androidx.work.NetworkType
import androidx.work.OneTimeWorkRequest
import androidx.work.OutOfQuotaPolicy
import androidx.work.PeriodicWorkRequest
import androidx.work.WorkManager
import java.util.concurrent.TimeUnit

/**
 * Background mode's triggers. A personal phone the user does not open
 * falls into a low App Standby bucket (RARE: jobs about once a day), and
 * spends the night in Doze (jobs only in maintenance windows), so the
 * periodic WorkManager job alone measured nothing overnight. Two triggers
 * now, every 15 minutes:
 *
 *  - an inexact AlarmManager.setAndAllowWhileIdle alarm (no exact-alarm
 *    permission), which fires in Doze too, and which AlarmReceiver turns
 *    into an *expedited* one-time WorkManager job. An expedited job runs
 *    at once, with network, in Doze and in Battery Saver, within a quota
 *    set by the standby bucket: generous for an app exempt from battery
 *    optimisation (bucket EXEMPTED, which never falls to RARE), smaller
 *    otherwise; out of quota it runs as an ordinary job. Chosen over a
 *    foreground service started from the alarm: since Android 12 an
 *    inexact alarm does not allow starting one from the background, and a
 *    short job needs no notification;
 *  - the periodic WorkManager job, as before, for when the alarm is held
 *    back (a phone maker's own app killer).
 *
 * Each alarm sets the next; a run or an opening of the app sets it again
 * when it is overdue, since a phone maker's freezer may drop a frozen app's
 * alarm (seen on Samsung with the app not exempt).
 *
 * A round runs at most once per MIN_GAP whichever trigger comes first
 * (RoundWorker). Each round still asks for the cellular network and
 * releases it, and the Go core keeps to the metered budget.
 */
object Background {
    const val INTERVAL_MS = 15 * 60 * 1000L
    const val MIN_GAP_MS = 10 * 60 * 1000L
    const val STALE_MS = 60 * 60 * 1000L
    private const val PERIODIC = "elpan-satellite-rounds"
    private const val NOW = "elpan-satellite-round-now"

    private fun prefs(ctx: Context) = ctx.getSharedPreferences("background", Context.MODE_PRIVATE)

    private fun alarmIntent(ctx: Context): PendingIntent = PendingIntent.getBroadcast(
        ctx, 0, Intent(ctx, AlarmReceiver::class.java),
        PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_UPDATE_CURRENT
    )

    /** Background mode on: the periodic job and the next alarm. */
    fun start(ctx: Context) {
        val app = ctx.applicationContext
        val req = PeriodicWorkRequest.Builder(RoundWorker::class.java, 15, TimeUnit.MINUTES)
            .setConstraints(Constraints.Builder().setRequiredNetworkType(NetworkType.CONNECTED).build())
            .build()
        WorkManager.getInstance(app).enqueueUniquePeriodicWork(PERIODIC, ExistingPeriodicWorkPolicy.KEEP, req)
        scheduleAlarm(app)
    }

    /** Background mode off (dedicated mode runs instead). */
    fun stop(ctx: Context) {
        val app = ctx.applicationContext
        WorkManager.getInstance(app).cancelUniqueWork(PERIODIC)
        WorkManager.getInstance(app).cancelUniqueWork(NOW)
        app.getSystemService(AlarmManager::class.java).cancel(alarmIntent(app))
    }

    /** The next alarm, INTERVAL_MS from now; inexact, allowed in Doze. */
    fun scheduleAlarm(ctx: Context) {
        val due = SystemClock.elapsedRealtime() + INTERVAL_MS
        ctx.getSystemService(AlarmManager::class.java)
            .setAndAllowWhileIdle(AlarmManager.ELAPSED_REALTIME_WAKEUP, due, alarmIntent(ctx))
        prefs(ctx).edit().putLong("alarmDue", due).apply()
    }

    /**
     * Sets the alarm again only when it should have fired by now and did
     * not (dropped: a phone maker's freezer), or none is known. Setting it
     * from every run would push it back each time the periodic job runs,
     * and it would never fire.
     */
    fun ensureAlarm(ctx: Context) {
        val due = prefs(ctx).getLong("alarmDue", 0)
        val now = SystemClock.elapsedRealtime()
        // An inexact alarm may come up to 75% of its interval late; a due
        // time further ahead than one interval is from before a reboot.
        if (due == 0L || now > due + INTERVAL_MS || due > now + INTERVAL_MS) scheduleAlarm(ctx)
    }

    /** A round now, as an expedited job (an ordinary one when out of quota). */
    fun roundNow(ctx: Context) {
        val req = OneTimeWorkRequest.Builder(RoundWorker::class.java)
            .setInputData(androidx.work.Data.Builder().putString("trigger", "alarm").build())
            .setExpedited(OutOfQuotaPolicy.RUN_AS_NON_EXPEDITED_WORK_REQUEST)
            .setConstraints(Constraints.Builder().setRequiredNetworkType(NetworkType.CONNECTED).build())
            .build()
        WorkManager.getInstance(ctx.applicationContext).enqueueUniqueWork(NOW, ExistingWorkPolicy.KEEP, req)
    }

    /**
     * Claims a round: false when one started less than MIN_GAP_MS ago (the
     * other trigger got there first).
     */
    @Synchronized
    fun claim(ctx: Context, now: Long = System.currentTimeMillis()): Boolean {
        val p = prefs(ctx)
        val last = p.getLong("started", 0)
        if (now - last in 0 until MIN_GAP_MS) return false
        p.edit().putLong("started", now).apply()
        return true
    }

    /** Gives a claim back (the run did nothing). */
    @Synchronized
    fun unclaim(ctx: Context) {
        prefs(ctx).edit().remove("started").apply()
    }

    fun finished(ctx: Context, result: String, trigger: String) {
        prefs(ctx).edit()
            .putLong("finished", System.currentTimeMillis())
            .putString("result", result)
            .putString("trigger", trigger)
            .apply()
    }

    /** When the last background run finished (0: never), what it did, and what started it. */
    fun last(ctx: Context): Triple<Long, String, String> {
        val p = prefs(ctx)
        return Triple(p.getLong("finished", 0), p.getString("result", "") ?: "", p.getString("trigger", "") ?: "")
    }

    fun exempt(ctx: Context): Boolean =
        ctx.getSystemService(PowerManager::class.java).isIgnoringBatteryOptimizations(ctx.packageName)
}

/** The while-idle alarm: the next one first, then a round as an expedited job. */
class AlarmReceiver : BroadcastReceiver() {
    override fun onReceive(context: Context, intent: Intent) {
        if (Satellite.mode(context) != Satellite.MODE_BACKGROUND || Satellite.config(context) == null) return
        Background.scheduleAlarm(context)
        Background.roundNow(context)
        Log.i(AndroidHost.TAG, "alarm: round requested")
    }
}
