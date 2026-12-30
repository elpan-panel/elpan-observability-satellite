package id.elpan.satellite

import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent

/**
 * After a reboot or an update of the app, the mode is put back in place:
 * dedicated mode's service, or background mode's alarm (alarms do not
 * survive either; the periodic job does).
 */
class BootReceiver : BroadcastReceiver() {
    override fun onReceive(context: Context, intent: Intent) {
        when (intent.action) {
            Intent.ACTION_BOOT_COMPLETED, Intent.ACTION_MY_PACKAGE_REPLACED -> Satellite.apply(context)
        }
    }
}
