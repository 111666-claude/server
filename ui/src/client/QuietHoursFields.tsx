import React from 'react';
import Box from '@mui/material/Box';
import FormControlLabel from '@mui/material/FormControlLabel';
import Switch from '@mui/material/Switch';
import TextField from '@mui/material/TextField';
import {NumberField} from '../common/NumberField';
import {IQuietHours} from '../types';

export interface QuietHoursFormValue extends IQuietHours {
    enabled: boolean;
}

export const defaultQuietHoursForm = (initial?: Partial<IQuietHours>): QuietHoursFormValue => ({
    enabled: Boolean(initial?.quietStart),
    quietStart: initial?.quietStart ?? '22:00',
    quietEnd: initial?.quietEnd ?? '08:00',
    quietPriority: initial?.quietPriority ?? 4,
    quietTimezone: initial?.quietTimezone ?? '',
});

// toQuietHoursPayload maps the form state to the API payload. When the window
// is disabled empty strings are sent so an existing configuration is cleared.
export const toQuietHoursPayload = (value: QuietHoursFormValue): IQuietHours =>
    value.enabled
        ? {
              quietStart: value.quietStart,
              quietEnd: value.quietEnd,
              quietPriority: Math.max(0, value.quietPriority),
              quietTimezone: value.quietTimezone.trim(),
          }
        : {quietStart: '', quietEnd: '', quietPriority: 0, quietTimezone: ''};

interface IProps {
    value: QuietHoursFormValue;
    onChange: (value: QuietHoursFormValue) => void;
}

// QuietHoursFields renders the optional per-client quiet window controls:
// a cross-midnight capable HH:MM window, an inclusive priority exception
// threshold and an optional IANA timezone (empty => server local time).
export const QuietHoursFields = ({value, onChange}: IProps) => {
    const set = (patch: Partial<QuietHoursFormValue>) => onChange({...value, ...patch});

    return (
        <Box className="quiet-hours" sx={{mt: 1}}>
            <FormControlLabel
                className="quiet-enabled"
                control={
                    <Switch
                        checked={value.enabled}
                        onChange={(event) => set({enabled: event.target.checked})}
                    />
                }
                label="Quiet hours: hold normal messages, push urgent alerts"
            />
            {value.enabled && (
                <>
                    <TextField
                        margin="dense"
                        className="quiet-start"
                        label="Window start (HH:MM)"
                        type="time"
                        value={value.quietStart}
                        onChange={(event) => set({quietStart: event.target.value})}
                        InputLabelProps={{shrink: true}}
                        fullWidth
                    />
                    <TextField
                        margin="dense"
                        className="quiet-end"
                        label="Window end (HH:MM, earlier than start = crosses midnight)"
                        type="time"
                        value={value.quietEnd}
                        onChange={(event) => set({quietEnd: event.target.value})}
                        InputLabelProps={{shrink: true}}
                        fullWidth
                    />
                    <NumberField
                        margin="dense"
                        className="quiet-priority"
                        label="Urgent threshold (priority >= this is pushed)"
                        value={value.quietPriority}
                        onChange={(priority) => set({quietPriority: priority})}
                        fullWidth
                    />
                    <TextField
                        margin="dense"
                        className="quiet-timezone"
                        label="Timezone (IANA, empty = server local)"
                        placeholder="Asia/Shanghai"
                        value={value.quietTimezone}
                        onChange={(event) => set({quietTimezone: event.target.value})}
                        fullWidth
                    />
                </>
            )}
        </Box>
    );
};
